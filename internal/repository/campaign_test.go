package repository_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"flashsale/internal/order"
	"flashsale/internal/repository"
	"gorm.io/gorm"
)

func verifyCampaigns(t *testing.T, db *gorm.DB, client *http.Client, first, second string) {
	t.Run("only accepts orders during campaign window", func(t *testing.T) {
		buyer, sku := campaignFixtures(t, db, 3)
		now := dbNow(t, db)
		future := createCampaign(t, client, first, sku, now.Add(time.Minute), now.Add(2*time.Minute))
		ended := createCampaign(t, client, first, sku, now.Add(-2*time.Minute), now.Add(-time.Minute))
		expectResponse(t, reserveCampaign(client, first, future.ID, buyer), 409, "campaign_inactive")
		res, err := client.Get(fmt.Sprintf("%s/campaigns/%d", second, future.ID))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var read order.Campaign
		if err := json.NewDecoder(res.Body).Decode(&read); err != nil || res.StatusCode != 200 || read != future {
			t.Fatalf("get future campaign: %+v, HTTP %d, %v", read, res.StatusCode, err)
		}
		missing, err := client.Get(fmt.Sprintf("%s/campaigns/%d", first, uint64(1)<<63))
		if err != nil {
			t.Fatal(err)
		}
		defer missing.Body.Close()
		if missing.StatusCode != 404 {
			t.Fatalf("missing campaign: HTTP %d", missing.StatusCode)
		}
		expectResponse(t, reserveCampaign(client, second, ended.ID, buyer), 409, "campaign_inactive")
		expectResponse(t, reserveCampaign(client, first, uint64(1)<<63, buyer), 404, "campaign_not_found")
		expectResponse(t, reserve(client, first, buyer, []order.Item{{SKUID: sku, Quantity: 1}}), 409, "stock_unavailable")
		_, regular := fixtures(t, db, 1)
		expectResponse(t, postJSON(client, first+"/campaigns", order.CampaignRequest{
			SKUID: regular[0], StartsAt: now, EndsAt: now.Add(time.Minute),
		}), 409, "sku_not_campaign_stock")
		expectResponse(t, postJSON(client, first+"/campaigns", order.CampaignRequest{
			SKUID: sku, StartsAt: now, EndsAt: now,
		}), 400, "invalid_request")
		expectResponse(t, postJSON(client, second+"/campaigns", order.CampaignRequest{
			SKUID: "DOES-NOT-EXIST", StartsAt: now, EndsAt: now.Add(time.Minute),
		}), 404, "sku_not_found")
		assertStock(t, db, sku, 3, 0)
		assertOrderCount(t, db, buyer, 0)
	})
	t.Run("same buyer with distinct keys only gets one unit across instances", func(t *testing.T) {
		buyer, sku := campaignFixtures(t, db, 10)
		now := dbNow(t, db)
		campaign := createCampaign(t, client, first, sku, now.Add(-time.Minute), now.Add(time.Minute))
		other := createCampaign(t, client, first, sku, now.Add(-time.Minute), now.Add(time.Minute))
		type result struct {
			response
			key string
		}
		const count = 24
		start := make(chan struct{})
		results := make(chan result, count)
		var wg sync.WaitGroup
		for i := range count {
			wg.Go(func() {
				<-start
				url := []string{first, second}[i%2]
				key := fmt.Sprintf("campaign-%d", i)
				results <- result{reserveCampaign(client, url, campaign.ID, buyer, key), key}
			})
		}
		close(start)
		wg.Wait()
		close(results)
		var winner result
		limited := 0
		for got := range results {
			if got.status == 201 && got.err == nil {
				winner = got
			} else {
				expectResponse(t, got.response, 409, "campaign_buyer_limit")
				limited++
			}
		}
		if limited != count-1 {
			t.Fatalf("expected one winner, got %d", count-limited)
		}
		res := createdOrder(t, winner.response)
		if res.CampaignID == nil || *res.CampaignID != campaign.ID || len(res.Items) != 1 || res.Items[0] != (order.Item{SKUID: sku, Quantity: 1}) {
			t.Fatalf("wrong campaign order: %+v", res)
		}
		assertStock(t, db, sku, 9, 1)
		assertOrderCount(t, db, buyer, 1)
		expectResponse(t, confirm(client, first, res.ID), 200, "")
		replay := reserveCampaign(client, second, campaign.ID, buyer, winner.key)
		expectResponse(t, replay, 200, "")
		var repeated order.Reservation
		if err := json.Unmarshal([]byte(replay.body), &repeated); err != nil || repeated.ID != res.ID || repeated.Status != order.Confirmed {
			t.Fatalf("campaign replay: %+v, %v", repeated, err)
		}
		expectResponse(t, reserveCampaign(client, second, campaign.ID, buyer, "different-key"), 409, "campaign_buyer_limit")
		expectResponse(t, reserveCampaign(client, first, other.ID, buyer, winner.key), 409, "idempotency_conflict")
		expectResponse(t, reserve(client, second, buyer, res.Items, winner.key), 409, "idempotency_conflict")
		createdOrder(t, reserveCampaign(client, first, other.ID, buyer, "new-campaign"))
		assertStock(t, db, sku, 8, 1, 1)
	})
	t.Run("buyers compete for last unit and expiration restores quota and stock", func(t *testing.T) {
		buyer, sku := campaignFixtures(t, db, 1)
		now := dbNow(t, db)
		campaign := createCampaign(t, client, first, sku, now.Add(-time.Minute), now.Add(time.Minute))
		firstOrder := createdOrder(t, reserveCampaign(client, first, campaign.ID, buyer, "first-key"))
		expectResponse(t, reserveCampaign(client, second, campaign.ID, buyer+1, "waiting"), 409, "stock_unavailable")
		expire := func(id uint64) {
			t.Helper()
			if err := db.Exec("UPDATE orders SET expires_at = UTC_TIMESTAMP(6) WHERE id = ?", id).Error; err != nil {
				t.Fatal(err)
			}
			if changed, err := repository.NewMySQL(db).Expire(context.Background(), id); err != nil || !changed {
				t.Fatalf("expire %d: %v, %v", id, changed, err)
			}
			assertStock(t, db, sku, 1, 0)
		}
		expire(firstOrder.ID)
		replay := reserveCampaign(client, second, campaign.ID, buyer, "first-key")
		expectResponse(t, replay, 200, "")
		var res order.Reservation
		if err := json.Unmarshal([]byte(replay.body), &res); err != nil || res.ID != firstOrder.ID || res.Status != order.Expired {
			t.Fatalf("expired replay: %+v, %v", res, err)
		}
		replacement := createdOrder(t, reserveCampaign(client, second, campaign.ID, buyer, "fresh-key"))
		if replacement.ID == firstOrder.ID {
			t.Fatal("expected a different order")
		}
		expire(replacement.ID)
		createdOrder(t, reserveCampaign(client, second, campaign.ID, buyer+1, "waiting"))
		assertStock(t, db, sku, 0, 1)
	})
	t.Run("request waiting on inventory is rejected if campaign ends", func(t *testing.T) {
		buyer, sku := campaignFixtures(t, db, 1)
		now := dbNow(t, db)
		campaign := createCampaign(t, client, first, sku, now.Add(-time.Minute), now.Add(800*time.Millisecond))
		tx := db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		var locked string
		if err := tx.Raw("SELECT sku_id FROM inventory WHERE sku_id = ? FOR UPDATE", sku).Scan(&locked).Error; err != nil || locked != sku {
			t.Fatalf("lock SKU %s: %s, %v", sku, locked, err)
		}
		result := make(chan response, 1)
		go func() { result <- reserveCampaign(client, second, campaign.ID, buyer, "at-end") }()
		select {
		case got := <-result:
			t.Fatalf("request did not wait on the inventory: %+v", got)
		case <-time.After(900 * time.Millisecond):
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
		expectResponse(t, <-result, 409, "campaign_inactive")
		assertStock(t, db, sku, 1, 0)
		assertOrderCount(t, db, buyer, 0)
	})
}

func createCampaign(t *testing.T, client *http.Client, url, sku string, start, end time.Time) order.Campaign {
	t.Helper()
	resp := postJSON(client, url+"/campaigns", order.CampaignRequest{SKUID: sku, StartsAt: start, EndsAt: end})
	var campaign order.Campaign
	if resp.err != nil || resp.status != http.StatusCreated {
		t.Fatalf("create campaign: %+v", resp)
	}
	if err := json.Unmarshal([]byte(resp.body), &campaign); err != nil || campaign.ID == 0 || campaign.SKUID != sku || !campaign.StartsAt.Equal(start.Truncate(time.Microsecond)) || !campaign.EndsAt.Equal(end.Truncate(time.Microsecond)) {
		t.Fatalf("invalid campaign: %+v, %v", campaign, err)
	}
	return campaign
}

func reserveCampaign(client *http.Client, url string, campaign, buyer uint64, key ...string) response {
	return postJSON(client, fmt.Sprintf("%s/campaigns/%d/orders", url, campaign), map[string]uint64{"buyer_id": buyer}, key...)
}

func campaignFixtures(t *testing.T, db *gorm.DB, quantity int) (uint64, string) {
	t.Helper()
	buyer, skus := fixtures(t, db, quantity)
	sku := skus[0]
	if err := db.Exec("UPDATE inventory SET campaign_only = TRUE WHERE sku_id = ?", sku).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err := db.Transaction(func(tx *gorm.DB) error {
			for _, sql := range []string{
				"DELETE r FROM order_requests r JOIN orders o ON r.order_id=o.id JOIN campaigns c ON o.campaign_id=c.id WHERE c.sku_id=?",
				"DELETE i FROM order_items i JOIN orders o ON i.order_id=o.id JOIN campaigns c ON o.campaign_id=c.id WHERE c.sku_id=?",
				"DELETE q FROM campaign_claims q JOIN campaigns c ON q.campaign_id=c.id WHERE c.sku_id=?",
				"DELETE o FROM orders o JOIN campaigns c ON o.campaign_id=c.id WHERE c.sku_id=?",
				"DELETE FROM campaigns WHERE sku_id=?",
			} {
				if err := tx.Exec(sql, sku).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Errorf("clean campaign fixtures: %v", err)
		}
	})
	return buyer, sku
}

func dbNow(t *testing.T, db *gorm.DB) time.Time {
	t.Helper()
	var now time.Time
	if err := db.Raw("SELECT UTC_TIMESTAMP(6)").Scan(&now).Error; err != nil || now.IsZero() {
		t.Fatalf("read database time: %v, %v", now, err)
	}
	return now
}

func expectResponse(t *testing.T, got response, status int, code string) {
	t.Helper()
	if got.err != nil || got.status != status {
		t.Fatalf("expected HTTP %d (%s), got %+v", status, code, got)
	}
	if code != "" {
		var detail struct {
			Error string `json:"error"`
		}
		if err := json.Unmarshal([]byte(got.body), &detail); err != nil || detail.Error != code {
			t.Fatalf("expected error %q, got %q (%v)", code, got.body, err)
		}
	}
}
