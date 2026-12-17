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
	if rows, err := a.Recent(ctx, buyer); err != nil || len(rows) != 0 {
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
	if rows, err := b.Recent(ctx, other); err != nil || len(rows) != 0 {
		t.Fatalf("cross-buyer read: %+v %v", rows, err)
	}
	if err := db.Exec("UPDATE products SET price_cents=600, name='Renamed' WHERE sku_id=?", x).Error; err != nil {
		t.Fatal(err)
	}
	if rows, err := a.Recent(ctx, buyer); err != nil || len(rows) != 1 || rows[0].Items[0].Name != "Original" || rows[0].Items[0].UnitPriceCents != 500 {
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
	if rows, err := b.Recent(ctx, other); err != nil || len(rows) == 0 || rows[0].ID == first.ID {
		t.Fatalf("wrong buyer history: %+v %v", rows, err)
	}
}
