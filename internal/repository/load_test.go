package repository_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"flashsale/internal/httpapi"
)

// TestLocalBurst measures one synchronized client-side burst per scenario.
// It only targets the two loopback test servers it starts itself.
func TestLocalBurst(t *testing.T) {
	if os.Getenv("FLASHSALE_LOAD_TEST") != "1" {
		t.Skip("set FLASHSALE_LOAD_TEST=1 to run local burst measurements")
	}
	if os.Getenv("MYSQL_TEST_DSN") == "" {
		t.Skip("set MYSQL_TEST_DSN to a local test database")
	}
	const requests = 100
	const quotaWindow = 30 * time.Second
	for _, tc := range []struct {
		name       string
		stock      int
		localSlots int
		redisQuota int
	}{
		{"all_stock_no_limit", requests, 0, 0},
		{"three_units_no_limit", 3, 0, 0},
		{"three_units_two_slots_per_instance", 3, 2, 0},
		{"all_stock_shared_redis_quota", requests, 0, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := httpapi.Config{Admission: httpapi.Admission{MaxInFlight: tc.localSlots}}
			configs := [2]httpapi.Config{cfg, cfg}
			if tc.redisQuota > 0 {
				configs, _, _ = redisOrderQuota(t, tc.localSlots, tc.redisQuota, quotaWindow)
			}
			db, client, urls := mysqlTestAPIWithConfig(t, configs)
			firstBuyer, sku := campaignFixtures(t, db, tc.stock)
			now := dbNow(t, db)
			campaign := createCampaign(t, client, urls[0], sku, now.Add(-time.Minute), now.Add(5*time.Minute))

			type sample struct {
				response
				latency  time.Duration
				instance int
			}
			start := make(chan struct{})
			samples := make(chan sample, requests)
			var ready, done sync.WaitGroup
			ready.Add(requests)
			for i := range requests {
				done.Go(func() {
					instance := i % len(urls)
					url, buyer := urls[instance], firstBuyer+uint64(i)
					key := fmt.Sprintf("burst-%d", i)
					ready.Done()
					<-start
					sent := time.Now()
					got := reserveCampaign(client, url, campaign.ID, buyer, key)
					samples <- sample{got, time.Since(sent), instance}
				})
			}
			ready.Wait()
			burstStart := time.Now()
			close(start)
			done.Wait()
			elapsed := time.Since(burstStart)
			close(samples)

			groups := map[string][]time.Duration{}
			counts := [2]map[string]uint64{{}, {}}
			for sample := range samples {
				result := burstOutcome(sample.response)
				groups[result] = append(groups[result], sample.latency)
				counts[sample.instance][result]++
				if result == "order_rate_limited" {
					seconds, err := strconv.Atoi(sample.retryAfter)
					if err != nil || seconds <= 0 || seconds > int(quotaWindow/time.Second) {
						t.Errorf("invalid Redis Retry-After: %q", sample.retryAfter)
					}
				}
				if result == "unexpected" {
					t.Errorf("unexpected result: %+v", sample.response)
				}
			}
			t.Logf("requests=%d instances=%d stock=%d slots_per_instance=%d shared_quota=%d window=%v wall=%v all_responses_per_second=%.0f",
				requests, len(urls), tc.stock, tc.localSlots, tc.redisQuota, quotaWindow, elapsed.Round(time.Millisecond), requests/elapsed.Seconds())
			for _, outcome := range []string{"created", "stock_unavailable", "order_busy", "order_rate_limited"} {
				times := groups[outcome]
				if len(times) == 0 {
					t.Logf("%s: n=0", outcome)
					continue
				}
				slices.Sort(times)
				t.Logf("%s: n=%d p50=%v p95=%v", outcome, len(times), percentile(times, 50), percentile(times, 95))
			}
			for i, url := range urls {
				assertReservationMetrics(t, client, url, requests/len(urls), counts[i])
			}
			if tc.stock == requests && tc.redisQuota == 0 {
				// Request 0 was created on instance 0. Replay it on instance 1.
				expectResponse(t, reserveCampaign(client, urls[1], campaign.ID, firstBuyer, "burst-0"), http.StatusOK, "")
				counts[1]["replayed"]++
				assertReservationMetrics(t, client, urls[1], requests/len(urls)+1, counts[1])
			}
			created := len(groups["created"])
			if created > tc.stock {
				t.Errorf("created=%d exceeds available stock=%d", created, tc.stock)
			}
			if tc.localSlots == 0 {
				if len(groups["order_busy"]) != 0 {
					t.Error("order_busy returned with local admission disabled")
				}
				wantCreated := tc.stock
				if tc.redisQuota > 0 {
					wantCreated = tc.redisQuota // This scenario has enough stock for the whole burst.
				}
				if created != wantCreated {
					t.Errorf("created=%d, want %d", created, wantCreated)
				}
			}
			wantRedisRejected := 0
			if tc.redisQuota > 0 {
				wantRedisRejected = requests - tc.redisQuota
			}
			if got := len(groups["order_rate_limited"]); got != wantRedisRejected {
				t.Errorf("Redis rejections=%d, want %d", got, wantRedisRejected)
			}
			for _, status := range []string{"all", "PENDING"} {
				query := db.Table("orders").Where("campaign_id = ?", campaign.ID)
				if status != "all" {
					query = query.Where("status = ?", status)
				}
				var count int64
				if err := query.Count(&count).Error; err != nil || count != int64(created) {
					t.Errorf("%s orders=%d, want %d: %v", status, count, created, err)
				}
			}
			assertStock(t, db, sku, int64(tc.stock-created), int64(created))
		})
	}
}

func assertReservationMetrics(t *testing.T, client *http.Client, url string, requests int, want map[string]uint64) {
	t.Helper()
	res, err := client.Get(url + "/internal/metrics/reservations")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var stats struct {
		Requests uint64            `json:"requests"`
		Outcomes map[string]uint64 `json:"outcomes"`
		Latency  []uint64          `json:"latency_counts"`
	}
	if err := json.NewDecoder(res.Body).Decode(&stats); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%s metrics status=%d err=%v", url, res.StatusCode, err)
	}
	var outcomes, latency uint64
	for outcome, got := range stats.Outcomes {
		if got != want[outcome] {
			t.Errorf("%s %s: service reported %d, client had %d", url, outcome, got, want[outcome])
		}
		outcomes += got
	}
	for _, count := range stats.Latency {
		latency += count
	}
	if stats.Requests != uint64(requests) || outcomes != stats.Requests || latency != stats.Requests {
		t.Errorf("%s requests=%d outcomes=%d histogram=%d, want %d each", url, stats.Requests, outcomes, latency, requests)
	}
	t.Logf("%s local metrics reconcile %d responses; latency buckets=%v", url, stats.Requests, stats.Latency)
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
		(got.status == http.StatusTooManyRequests && (detail.Error == "order_busy" || detail.Error == "order_rate_limited")) {
		return detail.Error
	}
	return "unexpected"
}

// Nearest-rank percentile; input is already sorted and nonempty.
func percentile(sorted []time.Duration, percent int) time.Duration {
	rank := (percent*len(sorted) + 99) / 100
	return sorted[rank-1].Round(time.Microsecond)
}
