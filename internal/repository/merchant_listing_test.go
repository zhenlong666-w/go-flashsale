package repository_test

import (
	"errors"
	"slices"
	"testing"

	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestMySQLMerchantListing(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	r1, r2 := repository.NewMySQL(db), repository.NewMySQL(db2)
	merchant, checkout := order.NewMerchantService(r1), order.NewCheckoutService(r2)
	ctx := t.Context()
	owner, other, buyer := createMerchant(t, db, "listing_a"), createMerchant(t, db, "listing_b"), testMerchantBuyer(t)
	publish := func(kind string, duration int) string {
		t.Helper()
		p, err := merchant.Publish(ctx, owner, order.MerchantProductRequest{SaleType: kind, Name: "listing test",
			Category: "test", Description: "integration test", PriceCents: 500,
			MerchantRoundRequest: order.MerchantRoundRequest{Stock: 4, DurationMinutes: duration}})
		if err != nil || !p.Listed {
			t.Fatalf("publish: %+v %v", p, err)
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
	first, sku := publish("regular", 0), publish("regular", 0)
	if first > sku { // The lower SKU is decremented first during checkout.
		first, sku = sku, first
	}
	flash := publish("flash_sale", 1)
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE i FROM checkout_items i JOIN checkout_orders o ON o.id=i.order_id WHERE o.buyer_id=?",
			"DELETE FROM checkout_orders WHERE buyer_id=?",
		} {
			if err := db.Exec(q, buyer).Error; err != nil {
				t.Error(err)
			}
		}
	})
	unlisted := false
	for _, tc := range []struct {
		owner uint64
		sku   string
		value *bool
		want  error
	}{
		{owner, sku, nil, order.ErrInvalidOrder},
		{other, sku, &unlisted, order.ErrMerchantProduct},
		{owner, "SHOP-DESKMAT", &unlisted, order.ErrMerchantProduct},
		{owner, flash, &unlisted, order.ErrMerchantListingNotEditable},
	} {
		if _, err := merchant.SetListing(ctx, tc.owner, tc.sku, order.MerchantListingRequest{Listed: tc.value}); !errors.Is(err, tc.want) {
			t.Fatalf("invalid listing case: %+v, got %v", tc, err)
		}
	}
	set := func(listed bool) error {
		got, err := merchant.SetListing(ctx, owner, sku, order.MerchantListingRequest{Listed: &listed})
		if err != nil {
			return err
		}
		if got.SKUID != sku || got.Listed != listed {
			return errors.New("incorrect listing receipt")
		}
		return nil
	}
	inCatalog := func(listed bool) {
		t.Helper()
		match := func(p order.Product) bool { return p.SKUID == sku }
		products, err := r2.Products(ctx)
		if err != nil || slices.ContainsFunc(products, match) != listed {
			t.Fatalf("public listing want %v, got error %v", listed, err)
		}
		products, err = merchant.Products(ctx, owner)
		i := slices.IndexFunc(products, match)
		if err != nil || i < 0 || products[i].Listed != listed {
			t.Fatalf("merchant listing want %v: %+v %v", listed, products, err)
		}
	}
	line := func(id string) order.CartLine {
		return order.CartLine{Item: order.Item{SKUID: id, Quantity: 1}, ExpectedPriceCents: 500}
	}
	stockIs := func(id string, available, sold int64) {
		t.Helper()
		stock, err := r1.Inventory(ctx, id)
		if err != nil || stock.Available != available || stock.Sold != sold || stock.Reserved != 0 {
			t.Fatalf("inventory %s: %+v %v", id, stock, err)
		}
	}
	inCatalog(true)
	original, replay, err := checkout.Submit(ctx, buyer, []order.CartLine{line(sku)}, "before-delisting")
	if err != nil || replay || original.TotalCents != 500 {
		t.Fatalf("original order: %+v %v %v", original, replay, err)
	}

	start, switched := make(chan struct{}), make(chan error, 1)
	go func() { <-start; switched <- set(false) }()
	close(start)
	raced, replay, err := checkout.Submit(ctx, buyer, []order.CartLine{line(sku)}, "concurrent-checkout")
	if e := <-switched; e != nil {
		t.Fatal(e)
	}
	sold := int64(1)
	switch {
	case err == nil && !replay && raced.TotalCents == 500:
		sold++
	case errors.Is(err, order.ErrCheckoutSKU):
	default:
		t.Fatalf("racing checkout: %+v %v %v", raced, replay, err)
	}
	t.Logf("competing checkout sold %d additional unit(s)", sold-1)
	if err := set(false); err != nil { // Same target is safe to repeat.
		t.Fatal(err)
	}
	inCatalog(false)
	basket := []order.CartLine{line(first), line(sku)}
	if _, _, err := checkout.Submit(ctx, buyer, basket, "stale-cart"); !errors.Is(err, order.ErrCheckoutSKU) {
		t.Fatalf("stale cart: %v", err)
	}
	stockIs(first, 4, 0)
	stockIs(sku, 4-sold, sold)
	again, replay, err := checkout.Submit(ctx, buyer, []order.CartLine{line(sku)}, "before-delisting")
	if err != nil || !replay || again.ID != original.ID || !slices.Equal(again.Items, original.Items) {
		t.Fatalf("replay while delisted: %+v %v %v", again, replay, err)
	}
	detail, err := checkout.Get(ctx, buyer, original.ID)
	if err != nil || detail.TotalCents != original.TotalCents || !slices.Equal(detail.Items, original.Items) {
		t.Fatalf("order detail after delisting: %+v %v", detail, err)
	}
	if _, err := checkout.Get(ctx, buyer+1, original.ID); !errors.Is(err, order.ErrOrderNotFound) {
		t.Fatalf("foreign buyer saw order detail: %v", err)
	}
	history, _, err := checkout.List(ctx, buyer, order.CheckoutQuery{})
	if err != nil || !slices.ContainsFunc(history, func(o order.CheckoutOrder) bool { return o.ID == original.ID && slices.Equal(o.Items, original.Items) }) {
		t.Fatalf("buyer history: %+v %v", history, err)
	}
	shopOrders, _, err := merchant.Checkouts(ctx, owner, order.CheckoutQuery{})
	if err != nil || !slices.ContainsFunc(shopOrders, func(o order.MerchantCheckout) bool {
		return o.OrderID == original.ID && slices.Equal(o.Items, original.Items)
	}) {
		t.Fatalf("shop history: %+v %v", shopOrders, err)
	}
	if err := set(true); err != nil {
		t.Fatal(err)
	}
	inCatalog(true)
	stockIs(sku, 4-sold, sold)
	fresh, replay, err := checkout.Submit(ctx, buyer, basket, "stale-cart")
	if err != nil || replay || fresh.TotalCents != 1000 || len(fresh.Items) != 2 {
		t.Fatalf("purchase after relisting: %+v %v %v", fresh, replay, err)
	}
	stockIs(first, 3, 1)
	stockIs(sku, 3-sold, sold+1)
}
