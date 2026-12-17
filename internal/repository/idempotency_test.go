package repository_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"flashsale/internal/order"
	"gorm.io/gorm"
)

func verifyIdempotency(t *testing.T, db *gorm.DB, client *http.Client, first, second string) {
	t.Run("same key across two instances reserves once", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 5, 5)
		start := make(chan struct{})
		results := make(chan response, 24)
		var wg sync.WaitGroup
		for i := range 24 {
			wg.Go(func() {
				<-start
				server := first
				items := []order.Item{{SKUID: skus[0], Quantity: 2}, {SKUID: skus[1], Quantity: 1}}
				if i%2 != 0 {
					server = second
					items = []order.Item{{SKUID: skus[1], Quantity: 1}, {SKUID: skus[0], Quantity: 1}, {SKUID: skus[0], Quantity: 1}}
				}
				results <- reserve(client, server, buyer, items, "checkout-42")
			})
		}
		close(start)
		wg.Wait()
		close(results)
		var id uint64
		var created, replayed int
		for got := range results {
			var res order.Reservation
			if got.err != nil || json.Unmarshal([]byte(got.body), &res) != nil || res.ID == 0 {
				t.Errorf("invalid response: %+v", got)
				continue
			}
			if id != 0 && id != res.ID {
				t.Errorf("got order %d, want %d", res.ID, id)
			}
			id = res.ID
			switch got.status {
			case http.StatusCreated:
				created++
			case http.StatusOK:
				replayed++
			default:
				t.Errorf("unexpected response: %+v", got)
			}
		}
		if created != 1 || replayed != 23 {
			t.Errorf("created = %d, replayed = %d; want 1/23", created, replayed)
		}
		got := reserve(client, second, buyer, []order.Item{{SKUID: skus[0], Quantity: 3}}, "checkout-42")
		if got.err != nil || got.status != http.StatusConflict || !strings.Contains(got.body, "idempotency_conflict") {
			t.Errorf("changed request: %+v", got)
		}
		assertOrderCount(t, db, buyer, 1)
		assertStock(t, db, skus[0], 3, 2)
		assertStock(t, db, skus[1], 4, 1)
	})
	t.Run("stock rejection does not consume an idempotency key", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1, 0)
		got := reserve(client, first, buyer, []order.Item{{SKUID: skus[1], Quantity: 1}}, "retry-after-shortage")
		if got.err != nil || got.status != http.StatusConflict || !strings.Contains(got.body, "stock_unavailable") {
			t.Fatalf("stock rejection: %+v", got)
		}
		createdOrder(t, reserve(client, second, buyer, []order.Item{{SKUID: skus[0], Quantity: 1}}, "retry-after-shortage"))
		assertOrderCount(t, db, buyer, 1)
		assertStock(t, db, skus[0], 0, 1)
	})
}
