package repository_test

import (
	"errors"
	"testing"

	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestMySQLMerchantPrice(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	r1, r2 := repository.NewMySQL(db), repository.NewMySQL(db2)
	a, b := order.NewMerchantService(r1), order.NewMerchantService(r2)
	buyer, checkout := testMerchantBuyer(t), order.NewCheckoutService(r2)
	ctx := t.Context()
	owner, other := createMerchant(t, db, "price_a"), createMerchant(t, db, "price_b")
	publish := func(saleType string, minutes int) string {
		t.Helper()
		p, err := a.Publish(ctx, owner, order.MerchantProductRequest{SaleType: saleType, Name: "price test",
			Category: "test", Description: "integration test", PriceCents: 500,
			MerchantRoundRequest: order.MerchantRoundRequest{Stock: 4, DurationMinutes: minutes}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			for _, table := range []string{"campaigns", "products", "inventory"} {
				if err := db.Exec("DELETE FROM "+table+" WHERE sku_id=?", p.SKUID).Error; err != nil {
					t.Error(err)
				}
			}
		})
		return p.SKUID
	}
	sku, flash := publish("regular", 0), publish("flash_sale", 1)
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
		next  uint
		want  error
	}{
		{other, sku, 600, order.ErrMerchantProduct},
		{owner, flash, 600, order.ErrMerchantPriceNotEditable},
		{owner, sku, 0, order.ErrInvalidOrder},
		{owner, sku, 10000000, order.ErrInvalidOrder},
	} {
		if _, err := a.SetPrice(ctx, tc.owner, tc.sku, order.MerchantPriceRequest{ExpectedPriceCents: 500, PriceCents: tc.next}); !errors.Is(err, tc.want) {
			t.Fatalf("pricing case: %+v, got %v", tc, err)
		}
	}
	buy := func(expected uint, key string) (order.CheckoutOrder, bool, error) {
		return checkout.Submit(ctx, buyer, []order.CartLine{{Item: order.Item{SKUID: sku, Quantity: 1}, ExpectedPriceCents: uint32(expected)}}, key)
	}
	original, replay, err := buy(500, "original-price")
	if err != nil || replay || original.TotalCents != 500 {
		t.Fatalf("initial checkout: %+v replay=%v err=%v", original, replay, err)
	}
	type result struct {
		price order.MerchantPrice
		err   error
	}
	ready, changed := make(chan struct{}), make(chan result, 2)
	for i, service := range []*order.MerchantService{a, b} {
		go func() {
			<-ready
			p, e := service.SetPrice(ctx, owner, sku, order.MerchantPriceRequest{ExpectedPriceCents: 500, PriceCents: uint(600 + i*100)})
			changed <- result{p, e}
		}()
	}
	close(ready)
	winner, conflicts := uint(0), 0
	for range 2 {
		got := <-changed
		if errors.Is(got.err, order.ErrPriceChanged) {
			conflicts++
		} else if got.err != nil || got.price.SKUID != sku || (got.price.PriceCents != 600 && got.price.PriceCents != 700) {
			t.Fatalf("unexpected competing update: %+v", got)
		} else {
			winner = got.price.PriceCents
		}
	}
	if winner == 0 || conflicts != 1 {
		t.Fatalf("competing edits: winner=%d conflicts=%d", winner, conflicts)
	}
	if _, _, err := buy(500, "stale-quote"); !errors.Is(err, order.ErrPriceChanged) {
		t.Fatalf("stale quote: %v", err)
	}

	start := make(chan struct{})
	go func() {
		<-start
		p, e := a.SetPrice(ctx, owner, sku, order.MerchantPriceRequest{ExpectedPriceCents: winner, PriceCents: 800})
		changed <- result{p, e}
	}()
	close(start)
	raced, replay, err := buy(winner, "racing-checkout")
	if got := <-changed; got.err != nil || got.price.PriceCents != 800 {
		t.Fatalf("racing price update: %+v", got)
	}
	sold := int64(1)
	if err == nil {
		sold++
		if replay || raced.TotalCents != uint64(winner) || len(raced.Items) != 1 || raced.Items[0].UnitPriceCents != uint32(winner) {
			t.Fatalf("racing checkout accepted a different quote: %+v", raced)
		}
	} else if !errors.Is(err, order.ErrPriceChanged) {
		t.Fatalf("racing checkout: %v", err)
	}
	stock, err := r1.Inventory(ctx, sku)
	if err != nil || stock.Available != 4-sold || stock.Sold != sold || stock.Reserved != 0 {
		t.Fatalf("inventory after racing price update: %+v %v", stock, err)
	}
	fresh, replay, err := buy(800, "stale-quote")
	if err != nil || replay || fresh.TotalCents != 800 {
		t.Fatalf("refreshing previously rejected quote: %+v replay=%v err=%v", fresh, replay, err)
	}
	again, replay, err := buy(500, "original-price")
	if err != nil || !replay || again.ID != original.ID || again.TotalCents != 500 || len(again.Items) != 1 || again.Items[0].UnitPriceCents != 500 {
		t.Fatalf("historical receipt after price edits: %+v replay=%v err=%v", again, replay, err)
	}
}
