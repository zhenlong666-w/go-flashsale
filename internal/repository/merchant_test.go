package repository_test

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"

	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestMySQLMerchantRounds(t *testing.T) {
	db, _, _ := mysqlTestAPI(t, 0)
	db2, _, _ := mysqlTestAPI(t, 0)
	a, b := repository.NewMySQL(db), repository.NewMySQL(db2)
	sa, sb := order.NewMerchantService(a), order.NewMerchantService(b)
	ctx := t.Context()
	createOwner := func(label string) uint64 {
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
	owner, other := createOwner("a"), createOwner("b")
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
	if _, err := sa.OpenRound(ctx, owner, listing.SKUID, req); !errors.Is(err, order.ErrMerchantRegularProduct) {
		t.Fatalf("owner opened regular listing: %v", err)
	}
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

func testMerchantBuyer(t *testing.T) uint64 {
	t.Helper()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint64(nonce[:])>>1 | 1<<62
}
