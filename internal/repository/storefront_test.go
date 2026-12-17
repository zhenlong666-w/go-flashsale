package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"flashsale/internal/order"
)

func TestMySQLStorefront(t *testing.T) {
	db, client, urls := mysqlTestAPI(t, 0)
	buyer, sku := campaignFixtures(t, db, 3)
	other, otherSKU := fixtures(t, db, 2)
	if err := db.Exec(`INSERT INTO products (sku_id, name, description, category, price_cents, display_order)
		VALUES (?, 'Test product', 'Test description', 'Test', 19900, 100)`, sku).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DELETE FROM products WHERE sku_id = ?", sku).Error; err != nil {
			t.Error(err)
		}
	})
	get := func(path string, status int, dest any) {
		t.Helper()
		res, err := client.Get(urls[1] + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("%s: HTTP %d, want %d", path, res.StatusCode, status)
		}
		if dest != nil {
			if err := json.NewDecoder(res.Body).Decode(dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	product := func() order.Product {
		t.Helper()
		var products []order.Product
		get("/products", http.StatusOK, &products)
		for _, p := range products {
			if p.SKUID == sku {
				return p
			}
		}
		t.Fatal("missing fixture catalog product")
		return order.Product{}
	}
	if p := product(); p.Campaign != nil || p.Available != 3 || p.PriceCents != 19900 || p.Name != "Test product" {
		t.Fatalf("wrong product before activity: %+v", p)
	}
	path := fmt.Sprintf("/orders?buyer_id=%d", buyer)
	var orders []order.Reservation
	get(path, http.StatusOK, &orders)
	if orders == nil || len(orders) != 0 {
		t.Fatalf("expected empty JSON array, got %+v", orders)
	}
	get("/orders?buyer_id=0", http.StatusBadRequest, nil)
	get("/orders", http.StatusBadRequest, nil)
	now := dbNow(t, db)
	old := createCampaign(t, client, urls[0], sku, now.Add(-time.Minute), now.Add(time.Minute))
	first := createdOrder(t, reserveCampaign(client, urls[0], old.ID, buyer))
	current := createCampaign(t, client, urls[0], sku, now.Add(-time.Minute), now.Add(time.Minute))
	second := createdOrder(t, reserveCampaign(client, urls[0], current.ID, buyer))
	createdOrder(t, reserve(client, urls[0], other, []order.Item{{SKUID: otherSKU[0], Quantity: 1}}))
	expectResponse(t, confirm(client, urls[0], second.ID), http.StatusOK, "")
	if p := product(); p.Campaign == nil || *p.Campaign != current || p.Available != 1 || p.Reserved != 1 || p.Sold != 1 {
		t.Fatalf("wrong product after orders: %+v (activity %+v)", p, p.Campaign)
	}
	get(path, http.StatusOK, &orders)
	if len(orders) != 2 || orders[0].ID != second.ID || orders[0].Status != order.Confirmed || orders[1].ID != first.ID ||
		orders[1].BuyerID != buyer || len(orders[0].Items) != 1 || orders[0].Items[0].SKUID != sku {
		t.Fatalf("wrong order list: %+v", orders)
	}
}
