package repository_test

import (
	"errors"
	"sync"
	"testing"

	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestMySQLMerchantRestock(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	repo, repo2 := repository.NewMySQL(db), repository.NewMySQL(db2)
	a, b := order.NewMerchantService(repo), order.NewMerchantService(repo2)
	checkout := order.NewCheckoutService(repo2)
	ctx := t.Context()
	owner, other := createMerchant(t, db, "restock_a"), createMerchant(t, db, "restock_b")
	publish := func(saleType string, schedule int) string {
		t.Helper()
		p, err := a.Publish(ctx, owner, order.MerchantProductRequest{
			SaleType: saleType, Name: "restock test", Category: "test", Description: "integration test", PriceCents: 500,
			MerchantRoundRequest: order.MerchantRoundRequest{Stock: 3, DurationMinutes: schedule},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, table := range []string{"merchant_restocks", "campaigns", "products", "inventory"} {
				if err := db.Exec("DELETE FROM "+table+" WHERE sku_id=?", p.SKUID).Error; err != nil {
					t.Error(err)
				}
			}
		})
		return p.SKUID
	}
	sku, flash := publish("regular", 0), publish("flash_sale", 1)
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
	for _, tc := range []struct {
		owner uint64
		sku   string
		qty   int64
		key   string
		want  error
	}{
		{other, sku, 2, "key", order.ErrMerchantProduct},
		{other, flash, 2, "key", order.ErrMerchantProduct},
		{owner, flash, 2, "key", order.ErrMerchantFlashSaleProduct},
		{owner, sku, 0, "key", order.ErrInvalidOrder},
		{owner, sku, 1001, "key", order.ErrInvalidOrder},
		{owner, sku, 2, "two keys", order.ErrInvalidOrder},
	} {
		if _, _, err := a.Restock(ctx, tc.owner, tc.sku, tc.qty, tc.key); !errors.Is(err, tc.want) {
			t.Fatalf("restock %+v: got %v", tc, err)
		}
	}
	runTogether := func(tasks ...func()) {
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, task := range tasks {
			wg.Go(func() { <-start; task() })
		}
		close(start)
		wg.Wait()
	}
	type result struct {
		receipt order.RestockReceipt
		replay  bool
		err     error
	}
	var x, y result
	runTogether(func() { x.receipt, x.replay, x.err = a.Restock(ctx, owner, sku, 7, "once") },
		func() { y.receipt, y.replay, y.err = b.Restock(ctx, owner, sku, 7, "once") })
	want := order.RestockReceipt{SKUID: sku, Quantity: 7, AvailableAfter: 10}
	if x.err != nil || y.err != nil || x.replay == y.replay || x.receipt != want || y.receipt != want {
		t.Fatalf("concurrent duplicate: %+v / %+v", x, y)
	}
	if _, _, err := b.Restock(ctx, owner, sku, 6, "once"); !errors.Is(err, order.ErrIdempotencyConflict) {
		t.Fatalf("changed quantity: %v", err)
	}
	add := func(service *order.MerchantService, qty int64, key string) func() {
		return func() {
			if _, replay, err := service.Restock(ctx, owner, sku, qty, key); err != nil || replay {
				t.Errorf("delivery: replay=%v err=%v", replay, err)
			}
		}
	}
	runTogether(add(a, 3, "delivery-1"), add(b, 5, "delivery-2"), func() {
		_, replay, err := checkout.Submit(ctx, buyer, []order.CartLine{{
			Item: order.Item{SKUID: sku, Quantity: 2}, ExpectedPriceCents: 500,
		}}, "buy-during-restock")
		if err != nil || replay {
			t.Errorf("checkout: replay=%v err=%v", replay, err)
		}
	})
	if receipt, replay, err := b.Restock(ctx, owner, sku, 7, "once"); err != nil || !replay || receipt != want {
		t.Fatalf("original receipt after other changes: %+v replay=%v err=%v", receipt, replay, err)
	}
	if stock, err := repo.Inventory(ctx, sku); err != nil || stock.Available != 16 || stock.Sold != 2 || stock.Reserved != 0 {
		t.Fatalf("final inventory: %+v err=%v", stock, err)
	}
	var count int64
	if err := db.Table("merchant_restocks").Where("sku_id = ?", sku).Count(&count).Error; err != nil || count != 3 {
		t.Fatalf("restock ledger entries: %d err=%v", count, err)
	}
}
