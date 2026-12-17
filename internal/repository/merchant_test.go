package repository_test

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"flashsale/internal/order"
	"flashsale/internal/repository"
	"gorm.io/gorm"
)

func TestMySQLMerchantRounds(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	a, b := repository.NewMySQL(db), repository.NewMySQL(db2)
	sa, sb := order.NewMerchantService(a), order.NewMerchantService(b)
	ctx := t.Context()
	owner, other := createMerchant(t, db, "a"), createMerchant(t, db, "b")
	req := order.MerchantRoundRequest{DurationMinutes: 10, Stock: 1}
	product, err := sa.Publish(ctx, owner, order.MerchantProductRequest{
		Name: "测试商品", Description: "并发开场验证", Category: "数码", PriceCents: 999,
		MerchantRoundRequest: req,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE x FROM order_requests x JOIN orders o ON o.id=x.order_id JOIN campaigns c ON c.id=o.campaign_id WHERE c.sku_id=?",
			"DELETE x FROM campaign_claims x JOIN campaigns c ON c.id=x.campaign_id WHERE c.sku_id=?",
			"DELETE x FROM order_items x WHERE x.sku_id=?",
			"DELETE o FROM orders o JOIN campaigns c ON c.id=o.campaign_id WHERE c.sku_id=?",
			"DELETE FROM campaigns WHERE sku_id=?", "DELETE FROM products WHERE sku_id=?", "DELETE FROM inventory WHERE sku_id=?",
		} {
			if err := db.Exec(q, product.SKUID).Error; err != nil {
				t.Error(err)
			}
		}
	})
	if product.Campaign == nil || product.StoreName != "Integration Shop" || product.Available != 1 {
		t.Fatalf("publish: %+v", product)
	}
	if rows, err := sb.Products(ctx, other); err != nil || len(rows) != 0 {
		t.Fatalf("other store products: %+v %v", rows, err)
	}
	if _, err := sb.OpenRound(ctx, other, product.SKUID, req); !errors.Is(err, order.ErrMerchantProduct) {
		t.Fatalf("non-owner opened round: %v", err)
	}
	if _, err := a.CreateCampaign(ctx, *product.Campaign); !errors.Is(err, order.ErrMerchantProduct) {
		t.Fatalf("legacy route service bypass: %v", err)
	}
	if _, err := sa.OpenRound(ctx, owner, product.SKUID, req); !errors.Is(err, order.ErrMerchantCampaign) {
		t.Fatalf("overlapping round: %v", err)
	}
	buyer := testMerchantBuyer(t)
	orderService := order.NewService(a)
	booked, replay, err := orderService.ReserveCampaign(ctx, product.Campaign.ID, buyer, "merchant-it")
	if err != nil || replay || booked.Status != order.Pending {
		t.Fatalf("reserve: %+v %v %v", booked, replay, err)
	}
	if rows, err := sa.Orders(ctx, owner); err != nil || len(rows) != 1 || rows[0].ID != booked.ID || rows[0].PriceCents != 999 {
		t.Fatalf("owner orders: %+v %v", rows, err)
	}
	if rows, err := sb.Orders(ctx, other); err != nil || len(rows) != 0 {
		t.Fatalf("other store orders: %+v %v", rows, err)
	}
	if err := db.Exec("UPDATE campaigns SET starts_at=UTC_TIMESTAMP(6)-INTERVAL 2 MINUTE, ends_at=UTC_TIMESTAMP(6)-INTERVAL 1 MINUTE WHERE id=?", product.Campaign.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := sa.OpenRound(ctx, owner, product.SKUID, req); !errors.Is(err, order.ErrMerchantCampaign) {
		t.Fatalf("round despite pending reservation: %v", err)
	}
	if got, err := orderService.Confirm(ctx, booked.ID, buyer); err != nil || got.Status != order.Confirmed {
		t.Fatalf("confirm: %+v %v", got, err)
	}
	start, results := make(chan struct{}), make(chan error, 2)
	var wg sync.WaitGroup
	for _, s := range []*order.MerchantService{sa, sb} {
		wg.Go(func() { <-start; _, err := s.OpenRound(ctx, owner, product.SKUID, req); results <- err })
	}
	close(start)
	wg.Wait()
	close(results)
	success, busy := 0, 0
	for err := range results {
		switch {
		case err == nil:
			success++
		case errors.Is(err, order.ErrMerchantCampaign):
			busy++
		default:
			t.Errorf("concurrent open: %v", err)
		}
	}
	if success != 1 || busy != 1 {
		t.Fatalf("concurrent open success=%d busy=%d", success, busy)
	}
	stock, err := a.Inventory(ctx, product.SKUID)
	if err != nil || stock.Available != 1 || stock.Reserved != 0 || stock.Sold != 1 {
		t.Fatalf("stock incremented once: %+v %v", stock, err)
	}

	regular := order.MerchantProductRequest{
		SaleType: "regular", Name: "常售配件", Description: "无场次的普通商品", Category: "数码", PriceCents: 1299,
		MerchantRoundRequest: order.MerchantRoundRequest{Stock: 3},
	}
	for _, invalid := range []order.MerchantRoundRequest{{Stock: 0}, {Stock: 1001}, {Stock: 3, DelayMinutes: 1}, {Stock: 3, DurationMinutes: 1}} {
		bad := regular
		bad.MerchantRoundRequest = invalid
		if _, err := sa.Publish(ctx, owner, bad); !errors.Is(err, order.ErrInvalidOrder) {
			t.Fatalf("invalid regular listing %+v: %v", bad, err)
		}
	}
	listing, err := sa.Publish(ctx, owner, regular)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{"DELETE FROM campaigns WHERE sku_id=?", "DELETE FROM products WHERE sku_id=?", "DELETE FROM inventory WHERE sku_id=?"} {
			if err := db.Exec(q, listing.SKUID).Error; err != nil {
				t.Error(err)
			}
		}
	})
	if listing.CampaignOnly || listing.Campaign != nil || listing.Available != 3 || listing.StoreName != "Integration Shop" {
		t.Fatalf("regular listing: %+v", listing)
	}
	if _, err := sb.OpenRound(ctx, other, listing.SKUID, req); !errors.Is(err, order.ErrMerchantProduct) {
		t.Fatalf("non-owner regular listing: %v", err)
	}
	t.Run("regular rejection does not wait for buyer inventory lock", func(t *testing.T) {
		checkoutTx := db2.WithContext(t.Context()).Begin()
		if checkoutTx.Error != nil {
			t.Fatal(checkoutTx.Error)
		}
		defer checkoutTx.Rollback()
		var sku string
		if err := checkoutTx.Raw("SELECT sku_id FROM inventory WHERE sku_id=? FOR UPDATE", listing.SKUID).Row().Scan(&sku); err != nil {
			t.Fatal(err)
		}
		attempt, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := sa.OpenRound(attempt, owner, listing.SKUID, req); !errors.Is(err, order.ErrMerchantRegularProduct) {
			t.Fatalf("regular round must be rejected without waiting on inventory: %v", err)
		}
		if _, err := sa.OpenRound(attempt, other, listing.SKUID, req); !errors.Is(err, order.ErrMerchantProduct) {
			t.Fatalf("regular product type leaked to another store: %v", err)
		}
	})
	rows, err := sb.Products(ctx, owner)
	if err != nil || len(rows) != 2 {
		t.Fatalf("store catalog: %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.SKUID == listing.SKUID && (row.CampaignOnly || row.Campaign != nil || row.Available != 3) {
			t.Fatalf("opposite pool reads invalid regular listing: %+v", row)
		}
	}
}

func TestMySQLMerchantCheckoutSlices(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	a := order.NewMerchantService(repository.NewMySQL(db))
	b := order.NewMerchantService(repository.NewMySQL(db2))
	checkout := order.NewCheckoutService(repository.NewMySQL(db2))
	ctx := t.Context()
	owner, other, empty := createMerchant(t, db, "slice_a"), createMerchant(t, db, "slice_b"), createMerchant(t, db, "slice_c")
	publish := func(id uint64, name string, cents uint) order.CartLine {
		t.Helper()
		p, err := a.Publish(ctx, id, order.MerchantProductRequest{
			SaleType: "regular", Name: name, Category: "test", Description: "checkout fixture", PriceCents: cents,
			MerchantRoundRequest: order.MerchantRoundRequest{Stock: 40},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, query := range []string{"DELETE FROM products WHERE sku_id=?", "DELETE FROM inventory WHERE sku_id=?"} {
				if err := db.Exec(query, p.SKUID).Error; err != nil {
					t.Error(err)
				}
			}
		})
		return order.CartLine{Item: order.Item{SKUID: p.SKUID, Quantity: 1}, ExpectedPriceCents: uint32(cents)}
	}
	x, y, z := publish(owner, "first snapshot", 900), publish(owner, "second snapshot", 1200), publish(other, "other shop", 500)
	buyer := testMerchantBuyer(t)
	t.Cleanup(func() {
		for _, query := range []string{
			"DELETE i FROM checkout_items i JOIN checkout_orders o ON o.id=i.order_id WHERE o.buyer_id=?",
			"DELETE FROM checkout_orders WHERE buyer_id=?",
		} {
			if err := db.Exec(query, buyer).Error; err != nil {
				t.Error(err)
			}
		}
	})
	var all []order.CheckoutOrder
	for i := 0; i < 31; i++ {
		got, replay, err := checkout.Submit(ctx, buyer, []order.CartLine{x, y, z}, fmt.Sprintf("merchant-slice-%d", i))
		if err != nil || replay || got.TotalCents != 2600 {
			t.Fatalf("checkout %d: %+v %v %v", i, got, replay, err)
		}
		all = append(all, got)
	}
	if err := db.Exec("UPDATE products SET name='new catalog name', price_cents=1 WHERE sku_id=?", x.SKUID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := checkout.Cancel(ctx, buyer, all[30].ID); err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct {
		owner, subtotal uint64
		items           int
	}{{owner, 2100, 2}, {other, 500, 1}} {
		rows, next, err := b.Checkouts(ctx, scope.owner, order.CheckoutQuery{})
		if err != nil || len(rows) != 30 || next != all[1].ID {
			t.Fatalf("checkout slices for %d: len=%d next=%d err=%v", scope.owner, len(rows), next, err)
		}
		tail, last, err := b.Checkouts(ctx, scope.owner, order.CheckoutQuery{Before: next})
		if err != nil || last != 0 || len(tail) != 1 || tail[0].OrderID != all[0].ID || len(tail[0].Items) != scope.items {
			t.Fatalf("last page: %+v next=%d err=%v", tail, last, err)
		}
		for i, row := range rows {
			want := all[30-i]
			if row.OrderID != want.ID || row.ShopCents != scope.subtotal || len(row.Items) != scope.items {
				t.Fatalf("order %d: %+v", i, row)
			}
			if i == 0 && row.Status != order.CheckoutCancelled {
				t.Fatalf("cancelled state missing: %+v", row)
			}
			for _, item := range row.Items {
				if (scope.owner == owner && item.SKUID != x.SKUID && item.SKUID != y.SKUID) || (scope.owner == other && item.SKUID != z.SKUID) {
					t.Fatalf("cross-shop line: %+v", item)
				}
				if item.SKUID == x.SKUID && (item.Name != "first snapshot" || item.UnitPriceCents != 900) {
					t.Fatalf("snapshot changed: %+v", item)
				}
			}
		}
	}
	if rows, next, err := b.Checkouts(ctx, empty, order.CheckoutQuery{Before: all[30].ID, Limit: 1}); err != nil || next != 0 || len(rows) != 0 {
		t.Fatalf("unrelated merchant: %+v next=%d err=%v", rows, next, err)
	}
	if rows, next, err := b.Checkouts(ctx, owner, order.CheckoutQuery{Status: order.CheckoutCancelled, Limit: 1}); err != nil || next != 0 || len(rows) != 1 || rows[0].OrderID != all[30].ID || len(rows[0].Items) != 2 {
		t.Fatalf("cancelled filter: %+v next=%d err=%v", rows, next, err)
	}
	if rows, next, err := b.Checkouts(ctx, owner, order.CheckoutQuery{Status: order.CheckoutReceived, Limit: 1}); err != nil || next != 0 || len(rows) != 0 {
		t.Fatalf("empty filter: %+v next=%d err=%v", rows, next, err)
	}
	pending := order.CheckoutQuery{Status: order.CheckoutPendingShipment, Limit: 2}
	page, next, err := b.Checkouts(ctx, owner, pending)
	if err != nil || len(page) != 2 || page[0].OrderID != all[29].ID || next != all[28].ID || page[1].OrderID != next || len(page[1].Items) != 2 {
		t.Fatalf("filter before paging: %+v next=%d err=%v", page, next, err)
	}
	// A newer order visible to this shop is inserted between page requests.
	writer := order.NewCheckoutService(repository.NewMySQL(db))
	if _, replay, err := writer.Submit(ctx, buyer, []order.CartLine{y}, "newer-between-pages"); err != nil || replay {
		t.Fatalf("insert after first page: replay=%v err=%v", replay, err)
	}
	pending.Before = next
	page, next, err = b.Checkouts(ctx, owner, pending)
	if err != nil || len(page) != 2 || page[0].OrderID != all[27].ID || next != all[26].ID || page[1].OrderID != next || len(page[1].Items) != 2 {
		t.Fatalf("cursor shifted after insert: %+v next=%d err=%v", page, next, err)
	}
}

func createMerchant(t *testing.T, db *gorm.DB, label string) uint64 {
	t.Helper()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("it_%s_%x", label, nonce)
	if err := db.Exec("INSERT INTO accounts (username, role, store_name, password_hash) VALUES (?, 'merchant', 'Integration Shop', ?)", name, make([]byte, 48)).Error; err != nil {
		t.Fatal(err)
	}
	var id uint64
	if err := db.Raw("SELECT id FROM accounts WHERE username = ?", name).Row().Scan(&id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DELETE FROM accounts WHERE id = ?", id).Error; err != nil {
			t.Error(err)
		}
	})
	return id
}

func testMerchantBuyer(t *testing.T) uint64 {
	t.Helper()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint64(nonce[:])>>1 | 1<<62
}
