package repository_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestMySQLCartCheckout(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	ctx := t.Context()
	ra := repository.NewMySQL(db)
	if err := ra.CheckCheckoutSchema(ctx); err != nil {
		t.Fatalf("checkout schema: %v", err)
	}
	a := order.NewCheckoutService(ra)
	b := order.NewCheckoutService(repository.NewMySQL(db2))
	buyer, other := testMerchantBuyer(t), testMerchantBuyer(t)
	prefix := fmt.Sprintf("IT-SHOP-%X", buyer)
	x, y := prefix+"-A", prefix+"-B"
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE i FROM checkout_items i JOIN checkout_orders o ON o.id=i.order_id WHERE o.buyer_id IN (?,?)",
			"DELETE FROM checkout_orders WHERE buyer_id IN (?,?)",
		} {
			if err := db.Exec(query, buyer, other).Error; err != nil {
				t.Error(err)
			}
		}
		for _, table := range []string{"products", "inventory"} {
			if err := db.Exec("DELETE FROM "+table+" WHERE sku_id IN (?,?)", x, y).Error; err != nil {
				t.Error(err)
			}
		}
	})
	for _, sku := range []string{x, y} {
		if err := db.Exec("INSERT INTO inventory (sku_id, available) VALUES (?, 2)", sku).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Exec("INSERT INTO products (sku_id, name, description, category, price_cents, display_order) VALUES (?, 'Original', 'Fixture', 'Fixture', 500, 200)", sku).Error; err != nil {
			t.Fatal(err)
		}
	}
	line := func(sku string, quantity int64, cents uint32) order.CartLine {
		return order.CartLine{Item: order.Item{SKUID: sku, Quantity: quantity}, ExpectedPriceCents: cents}
	}
	submit := func(s *order.CheckoutService, owner uint64, key string, lines ...order.CartLine) error {
		_, _, err := s.Submit(ctx, owner, lines, key)
		return err
	}
	stock := func(sku string, available, sold int64) {
		t.Helper()
		got, err := ra.Inventory(ctx, sku)
		if err != nil || got.Available != available || got.Reserved != 0 || got.Sold != sold {
			t.Fatalf("stock: %+v %v", got, err)
		}
	}
	if err := submit(a, buyer, "flash-sku", line("FLASH-KEYBOARD", 1, 19900)); !errors.Is(err, order.ErrCheckoutSKU) {
		t.Fatalf("campaign-only SKU: %v", err)
	}
	if err := submit(a, buyer, "rollback", line(x, 1, 500), line(y, 3, 500)); !errors.Is(err, order.ErrOutOfStock) {
		t.Fatalf("short stock: %v", err)
	}
	stock(x, 2, 0)
	if err := submit(a, buyer, "rollback", line(x, 1, 500), line(y, 1, 499)); !errors.Is(err, order.ErrPriceChanged) {
		t.Fatalf("stale price: %v", err)
	}
	stock(x, 2, 0)
	if rows, _, err := a.List(ctx, buyer, order.CheckoutQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("unexpected order after rollback: %+v %v", rows, err)
	}

	type result struct {
		order.CheckoutOrder
		replay bool
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for i, s := range []*order.CheckoutService{a, b} {
		items := []order.CartLine{line(x, 1, 500), line(y, 1, 500)}
		if i == 1 {
			items[0], items[1] = items[1], items[0]
		}
		go func() {
			<-start
			o, replay, err := s.Submit(ctx, buyer, items, "rollback")
			results <- result{o, replay, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.replay == second.replay || !reflect.DeepEqual(first.CheckoutOrder, second.CheckoutOrder) || first.TotalCents != 1000 || len(first.Items) != 2 {
		t.Fatalf("idempotent concurrency: %+v %+v", first, second)
	}
	stock(x, 1, 1)
	stock(y, 1, 1)
	if err := submit(b, buyer, "rollback", line(x, 1, 500)); !errors.Is(err, order.ErrIdempotencyConflict) {
		t.Fatalf("key reused: %v", err)
	}
	if rows, _, err := b.List(ctx, other, order.CheckoutQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("cross-buyer read: %+v %v", rows, err)
	}
	if err := db.Exec("UPDATE products SET price_cents=600, name='Renamed' WHERE sku_id=?", x).Error; err != nil {
		t.Fatal(err)
	}
	if rows, _, err := a.List(ctx, buyer, order.CheckoutQuery{}); err != nil || len(rows) != 1 || rows[0].Items[0].Name != "Original" || rows[0].Items[0].UnitPriceCents != 500 {
		t.Fatalf("snapshot changed: %+v %v", rows, err)
	}
	replayed, replay, err := b.Submit(ctx, buyer, []order.CartLine{line(y, 1, 500), line(x, 1, 500)}, "rollback")
	if err != nil || !replay || !reflect.DeepEqual(replayed, first.CheckoutOrder) {
		t.Fatalf("retry after repricing: %+v, %t, %v", replayed, replay, err)
	}

	start = make(chan struct{})
	errorsFound := make(chan error, 2)
	go func() { <-start; errorsFound <- submit(a, buyer, "race", line(x, 1, 600)) }()
	go func() { <-start; errorsFound <- submit(b, other, "rollback", line(x, 1, 600)) }() // old key is available to another buyer
	close(start)
	left, right := <-errorsFound, <-errorsFound
	if !((left == nil && errors.Is(right, order.ErrOutOfStock)) || (right == nil && errors.Is(left, order.ErrOutOfStock))) {
		t.Fatalf("last unit: %v %v", left, right)
	}
	stock(x, 0, 2)
	if err := submit(b, other, "unshared", line(y, 1, 500)); err != nil {
		t.Fatalf("second buyer could not order: %v", err)
	}
	if rows, _, err := b.List(ctx, other, order.CheckoutQuery{}); err != nil || len(rows) == 0 || rows[0].ID == first.ID {
		t.Fatalf("wrong buyer history: %+v %v", rows, err)
	}
}

func TestMySQLCheckoutFulfillment(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	ctx := t.Context()
	ra, rb := repository.NewMySQL(db), repository.NewMySQL(db2)
	a, b := order.NewCheckoutService(ra), order.NewCheckoutService(rb)
	buyer, other := testMerchantBuyer(t), testMerchantBuyer(t)
	sku := fmt.Sprintf("IT-FULFILL-%X", buyer)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := db.Exec(statement, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE i FROM checkout_items i JOIN checkout_orders o ON o.id=i.order_id WHERE o.buyer_id = ?",
			"DELETE FROM checkout_orders WHERE buyer_id = ?",
		} {
			if err := db.Exec(query, buyer).Error; err != nil {
				t.Error(err)
			}
		}
		for _, table := range []string{"products", "inventory"} {
			if err := db.Exec("DELETE FROM "+table+" WHERE sku_id = ?", sku).Error; err != nil {
				t.Error(err)
			}
		}
	})
	exec("INSERT INTO inventory (sku_id, available) VALUES (?, 2)", sku)
	exec("INSERT INTO products (sku_id, name, description, category, price_cents, display_order) VALUES (?, 'Fixture', 'Fixture', 'Fixture', 800, 200)", sku)
	lines := []order.CartLine{{Item: order.Item{SKUID: sku, Quantity: 1}, ExpectedPriceCents: 800}}
	create := func(key string) order.CheckoutOrder {
		t.Helper()
		o, replay, err := a.Submit(ctx, buyer, lines, key)
		if err != nil || replay || o.Status != order.CheckoutPendingShipment || o.ShippedAt != nil || o.ReceivedAt != nil {
			t.Fatalf("new order: %+v, %t, %v", o, replay, err)
		}
		return o
	}
	due, fresh := create("due"), create("fresh")
	// The fresh fixture stays ineligible even on a slow integration runner.
	exec("UPDATE checkout_orders SET created_at = UTC_TIMESTAMP(6) + INTERVAL 1 MINUTE WHERE id = ?", fresh.ID)
	if _, err := a.Receive(ctx, buyer, due.ID); !errors.Is(err, order.ErrCheckoutNotShipped) {
		t.Fatalf("signed before shipment: %v", err)
	}
	if _, err := b.Receive(ctx, other, due.ID); !errors.Is(err, order.ErrOrderNotFound) {
		t.Fatalf("another buyer could detect the pending order: %v", err)
	}
	exec("UPDATE checkout_orders SET created_at = UTC_TIMESTAMP(6) - INTERVAL 1 MINUTE WHERE id = ?", due.ID)
	type result struct {
		count int64
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, r := range []*repository.MySQL{ra, rb} {
		go func() {
			<-start
			n, err := r.ShipDueCheckouts(ctx, 50)
			results <- result{n, err}
		}()
	}
	close(start)
	left, right := <-results, <-results
	if left.err != nil || right.err != nil || left.count+right.count != 1 {
		t.Fatalf("one shipment in the isolated integration database: %+v %+v", left, right)
	}
	rows, _, err := a.List(ctx, buyer, order.CheckoutQuery{})
	if err != nil || len(rows) != 2 || rows[0].ID != fresh.ID || rows[0].Status != order.CheckoutPendingShipment || rows[0].ShippedAt != nil || rows[1].ID != due.ID || rows[1].Status != order.CheckoutShipped || rows[1].ShippedAt == nil || rows[1].ReceivedAt != nil {
		t.Fatalf("shipment eligibility: %+v %v", rows, err)
	}
	shippedAt := rows[1].ShippedAt
	if _, err := b.Receive(ctx, other, due.ID); !errors.Is(err, order.ErrOrderNotFound) {
		t.Fatalf("another buyer could receive the order: %v", err)
	}
	type receipt struct {
		order.CheckoutOrder
		err error
	}
	start = make(chan struct{})
	receipts := make(chan receipt, 2)
	for _, s := range []*order.CheckoutService{a, b} {
		go func() {
			<-start
			o, err := s.Receive(ctx, buyer, due.ID)
			receipts <- receipt{o, err}
		}()
	}
	close(start)
	first, second := <-receipts, <-receipts
	if first.err != nil || second.err != nil || !reflect.DeepEqual(first.CheckoutOrder, second.CheckoutOrder) || first.Status != order.CheckoutReceived || first.ReceivedAt == nil || first.ReceivedAt.Before(*shippedAt) || !reflect.DeepEqual(first.ShippedAt, shippedAt) {
		t.Fatalf("two identical receipts expected: %+v %+v", first, second)
	}
	replayed, replay, err := a.Submit(ctx, buyer, lines, "due")
	if err != nil || !replay || !reflect.DeepEqual(replayed, first.CheckoutOrder) || replayed.TotalCents != due.TotalCents || !reflect.DeepEqual(replayed.Items, due.Items) {
		t.Fatalf("replay preserves purchase snapshot and reports current status: %+v %t %v", replayed, replay, err)
	}
	stock, err := ra.Inventory(ctx, sku)
	if err != nil || stock.Available != 0 || stock.Reserved != 0 || stock.Sold != 2 {
		t.Fatalf("fulfillment touched inventory: %+v %v", stock, err)
	}
}

func TestMySQLCheckoutCancellation(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	ctx := t.Context()
	ra, rb := repository.NewMySQL(db), repository.NewMySQL(db2)
	a, b := order.NewCheckoutService(ra), order.NewCheckoutService(rb)
	buyer, other := testMerchantBuyer(t), testMerchantBuyer(t)
	firstSKU, secondSKU := fmt.Sprintf("IT-CANCEL-%X-A", buyer), fmt.Sprintf("IT-CANCEL-%X-B", buyer)
	exec := func(statement string, args ...any) {
		t.Helper()
		if err := db.Exec(statement, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE i FROM checkout_items i JOIN checkout_orders o ON o.id=i.order_id WHERE o.buyer_id = ?",
			"DELETE FROM checkout_orders WHERE buyer_id = ?",
		} {
			if err := db.Exec(query, buyer).Error; err != nil {
				t.Error(err)
			}
		}
		for _, table := range []string{"products", "inventory"} {
			if err := db.Exec("DELETE FROM "+table+" WHERE sku_id IN ?", []string{firstSKU, secondSKU}).Error; err != nil {
				t.Error(err)
			}
		}
	})
	for _, sku := range []string{firstSKU, secondSKU} {
		exec("INSERT INTO inventory (sku_id, available) VALUES (?, 5)", sku)
		exec("INSERT INTO products (sku_id, name, description, category, price_cents, display_order) VALUES (?, 'Fixture', 'Fixture', 'Fixture', 800, 200)", sku)
	}
	lines := []order.CartLine{
		{Item: order.Item{SKUID: secondSKU, Quantity: 1}, ExpectedPriceCents: 800},
		{Item: order.Item{SKUID: firstSKU, Quantity: 2}, ExpectedPriceCents: 800},
	}
	create := func(key string) order.CheckoutOrder {
		t.Helper()
		o, replay, err := a.Submit(ctx, buyer, lines, key)
		if err != nil || replay || o.Status != order.CheckoutPendingShipment || o.CancelledAt != nil {
			t.Fatalf("new order: %+v %t %v", o, replay, err)
		}
		return o
	}
	assertStock := func(sku string, available, sold int64) {
		t.Helper()
		stock, err := ra.Inventory(ctx, sku)
		if err != nil || stock.Available != available || stock.Reserved != 0 || stock.Sold != sold {
			t.Fatalf("stock %s: %+v %v", sku, stock, err)
		}
	}
	purchase := create("cancel-once")
	if _, err := b.Cancel(ctx, other, purchase.ID); !errors.Is(err, order.ErrOrderNotFound) {
		t.Fatalf("other buyer could detect or cancel order: %v", err)
	}
	// Force the second credit to fail, after the first SKU has been updated.
	exec("UPDATE inventory SET sold = 0 WHERE sku_id = ?", secondSKU)
	if _, err := a.Cancel(ctx, buyer, purchase.ID); err == nil {
		t.Fatal("cancellation succeeded with inconsistent inventory")
	}
	assertStock(firstSKU, 3, 2)
	assertStock(secondSKU, 4, 0)
	if history, _, err := a.List(ctx, buyer, order.CheckoutQuery{}); err != nil || len(history) != 1 || !reflect.DeepEqual(history[0], purchase) {
		t.Fatalf("failed credit changed order: %+v %v", history, err)
	}
	exec("UPDATE inventory SET sold = 1 WHERE sku_id = ?", secondSKU)

	type cancellation struct {
		order.CheckoutOrder
		err error
	}
	start := make(chan struct{})
	cancellations := make(chan cancellation, 2)
	for _, s := range []*order.CheckoutService{a, b} {
		go func() {
			<-start
			o, err := s.Cancel(ctx, buyer, purchase.ID)
			cancellations <- cancellation{o, err}
		}()
	}
	close(start)
	one, two := <-cancellations, <-cancellations
	if one.err != nil || two.err != nil || !reflect.DeepEqual(one.CheckoutOrder, two.CheckoutOrder) || one.Status != order.CheckoutCancelled || one.CancelledAt == nil || one.CancelledAt.Before(purchase.CreatedAt) || one.ShippedAt != nil || one.ReceivedAt != nil || one.TotalCents != purchase.TotalCents || !reflect.DeepEqual(one.Items, purchase.Items) {
		t.Fatalf("two equal cancellations preserving snapshot expected: %+v %+v", one, two)
	}
	if detail, err := b.Get(ctx, buyer, purchase.ID); err != nil || !reflect.DeepEqual(detail, one.CheckoutOrder) {
		t.Fatalf("cancelled detail: %+v %v", detail, err)
	}
	if _, err := b.Receive(ctx, buyer, purchase.ID); !errors.Is(err, order.ErrCheckoutNotShipped) {
		t.Fatalf("cancelled order could be received: %v", err)
	}
	if replayed, replay, err := b.Submit(ctx, buyer, lines, "cancel-once"); err != nil || !replay || !reflect.DeepEqual(replayed, one.CheckoutOrder) {
		t.Fatalf("replay recreated the cancelled order: %+v %t %v", replayed, replay, err)
	}
	assertStock(firstSKU, 5, 0)
	assertStock(secondSKU, 5, 0)

	// The already cancelled order is also old enough but must be ignored.
	due := create("race-shipment")
	exec("UPDATE checkout_orders SET created_at = UTC_TIMESTAMP(6) - INTERVAL 1 MINUTE WHERE id IN ?", []uint64{purchase.ID, due.ID})
	race := make(chan struct{})
	shipment := make(chan struct {
		count int64
		err   error
	}, 1)
	go func() {
		<-race
		n, err := rb.ShipDueCheckouts(ctx, 50)
		shipment <- struct {
			count int64
			err   error
		}{n, err}
	}()
	close(race)
	cancelled, cancelErr := a.Cancel(ctx, buyer, due.ID)
	shipped := <-shipment
	if shipped.err != nil {
		t.Fatal(shipped.err)
	}
	switch {
	case cancelErr == nil && shipped.count == 0 && cancelled.Status == order.CheckoutCancelled:
		assertStock(firstSKU, 5, 0)
		assertStock(secondSKU, 5, 0)
	case errors.Is(cancelErr, order.ErrCheckoutNotCancellable) && shipped.count == 1:
		assertStock(firstSKU, 3, 2)
		assertStock(secondSKU, 4, 1)
	default:
		t.Fatalf("expected exactly one of ship or cancel: %+v %v; rows shipped: %d", cancelled, cancelErr, shipped.count)
	}
}
