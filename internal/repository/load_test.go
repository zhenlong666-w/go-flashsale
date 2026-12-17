package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestLocalBurst measures one synchronized client-side burst per scenario.
// It only targets the two loopback test servers it starts itself.
func TestLocalBurst(t *testing.T) {
	if os.Getenv("FLASHSALE_LOAD_TEST") != "1" {
		t.Skip("set FLASHSALE_LOAD_TEST=1 to run local burst measurements")
	}
	const requests = 100
	for _, tc := range []struct {
		name  string
		stock int
		limit int
	}{
		{"all_stock_no_limit", requests, 0},
		{"three_units_no_limit", 3, 0},
		{"three_units_two_slots_per_instance", 3, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, client, urls := mysqlTestAPI(t, tc.limit)
			firstBuyer, sku := campaignFixtures(t, db, tc.stock)
			now := dbNow(t, db)
			campaign := createCampaign(t, client, urls[0], sku, now.Add(-time.Minute), now.Add(5*time.Minute))

			type sample struct {
				response
				latency time.Duration
			}
			start := make(chan struct{})
			samples := make(chan sample, requests)
			var ready, done sync.WaitGroup
			ready.Add(requests)
			for i := range requests {
				done.Go(func() {
					url, buyer := urls[i%len(urls)], firstBuyer+uint64(i)
					key := fmt.Sprintf("burst-%d", i)
					ready.Done()
					<-start
					sent := time.Now()
					got := reserveCampaign(client, url, campaign.ID, buyer, key)
					samples <- sample{got, time.Since(sent)}
				})
			}
			ready.Wait()
			burstStart := time.Now()
			close(start)
			done.Wait()
			elapsed := time.Since(burstStart)
			close(samples)

			groups := map[string][]time.Duration{}
			for sample := range samples {
				result := burstOutcome(sample.response)
				groups[result] = append(groups[result], sample.latency)
				if result == "unexpected" {
					t.Errorf("unexpected result: %+v", sample.response)
				}
			}
			t.Logf("requests=%d instances=%d stock=%d slots_per_instance=%d wall=%v all_responses_per_second=%.0f",
				requests, len(urls), tc.stock, tc.limit, elapsed.Round(time.Millisecond), requests/elapsed.Seconds())
			for _, outcome := range []string{"created", "stock_unavailable", "order_busy"} {
				times := groups[outcome]
				if len(times) == 0 {
					t.Logf("%s: n=0", outcome)
					continue
				}
				slices.Sort(times)
				t.Logf("%s: n=%d p50=%v p95=%v", outcome, len(times), percentile(times, 50), percentile(times, 95))
			}
			created := len(groups["created"])
			if created > tc.stock || tc.limit == 0 && created != tc.stock {
				t.Errorf("created=%d, stock=%d, limit=%d", created, tc.stock, tc.limit)
			}
			if tc.limit == 0 && len(groups["order_busy"]) != 0 {
				t.Error("order_busy returned with admission disabled")
			}
			var count int64
			if err := db.Table("orders").Where("campaign_id = ? AND status = 'PENDING'", campaign.ID).Count(&count).Error; err != nil || count != int64(created) {
				t.Errorf("pending orders=%d, want %d: %v", count, created, err)
			}
			assertStock(t, db, sku, int64(tc.stock-created), int64(created))
		})
	}
}

func burstOutcome(got response) string {
	if got.err != nil {
		return "unexpected"
	}
	if got.status == http.StatusCreated {
		return "created"
	}
	var detail struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal([]byte(got.body), &detail); err != nil {
		return "unexpected"
	}
	if (got.status == http.StatusConflict && detail.Error == "stock_unavailable") ||
		(got.status == http.StatusTooManyRequests && detail.Error == "order_busy") {
		return detail.Error
	}
	return "unexpected"
}

// Nearest-rank percentile; input is already sorted and nonempty.
func percentile(sorted []time.Duration, percent int) time.Duration {
	rank := (percent*len(sorted) + 99) / 100
	return sorted[rank-1].Round(time.Microsecond)
}
