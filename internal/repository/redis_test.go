package repository_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"flashsale/internal/httpapi"
	"flashsale/internal/order"
	"flashsale/internal/ratelimit"
	"github.com/redis/go-redis/v9"
)

func TestRedisSharedOrderLimit(t *testing.T) {
	url := os.Getenv("REDIS_TEST_URL")
	if url == "" || os.Getenv("MYSQL_TEST_DSN") == "" {
		t.Skip("set REDIS_TEST_URL and MYSQL_TEST_DSN to run the two-instance integration test")
	}
	clients := [2]*redis.Client{}
	admissions := [2]httpapi.Admission{}
	var tag [12]byte
	if _, err := rand.Read(tag[:]); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("flashsale:test:order-rate:%x", tag)
	const window = 4 * time.Second
	for i := range clients {
		opts, err := redis.ParseURL(url)
		if err != nil {
			t.Fatal("invalid REDIS_TEST_URL")
		}
		opts.ContextTimeoutEnabled = true
		opts.MaxRetries = -1
		opts.DialerRetries = 1
		rc := redis.NewClient(opts)
		clients[i] = rc
		t.Cleanup(func() { _ = rc.Close() })
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err = rc.Ping(ctx).Err()
		cancel()
		if err != nil {
			t.Fatalf("ping Redis: %v", err)
		}
		admissions[i] = httpapi.Admission{MaxInFlight: 16, RateLimiter: ratelimit.NewRedis(rc, key, 2, window)}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := clients[1].Del(ctx, key).Err(); err != nil {
			t.Errorf("delete test quota: %v", err)
		}
	})
	db, client, servers := mysqlTestAPIWithAdmission(t, admissions)
	buyer, skus := fixtures(t, db, 10)
	campaignBuyer, campaignSKU := campaignFixtures(t, db, 2)
	now := dbNow(t, db)
	campaign := createCampaign(t, client, servers[0], campaignSKU, now.Add(-time.Minute), now.Add(time.Minute))
	items := []order.Item{{SKUID: skus[0], Quantity: 1}}
	first := createdOrder(t, reserve(client, servers[0], buyer, items, "first"))

	const contenders = 12
	start := make(chan struct{})
	results := make(chan response, contenders)
	var wg sync.WaitGroup
	for i := range contenders {
		wg.Go(func() {
			<-start
			results <- reserve(client, servers[i%2], buyer, items, fmt.Sprintf("burst-%d", i))
		})
	}
	close(start)
	wg.Wait()
	close(results)
	passed := 0
	for got := range results {
		if got.err == nil && got.status == http.StatusCreated {
			passed++
		} else {
			assertRateLimited(t, got)
		}
	}
	if passed != 1 {
		t.Fatalf("shared window: %d of %d contenders passed after first of two slots used; want 1", passed, contenders)
	}
	assertRateLimited(t, reserveCampaign(client, servers[1], campaign.ID, campaignBuyer, "campaign"))
	assertOrderCount(t, db, buyer, 2)
	assertOrderCount(t, db, campaignBuyer, 0)
	assertStock(t, db, skus[0], 8, 2)
	assertStock(t, db, campaignSKU, 2, 0)
	expectResponse(t, confirm(client, servers[1], first.ID), http.StatusOK, "")
	assertStock(t, db, skus[0], 8, 1, 1)
	t.Log("two servers shared 2 slots: 2 orders created, 12 requests rate limited, confirmation still succeeded")

	ctx, cancel := context.WithTimeout(context.Background(), window+time.Second)
	defer cancel()
	for {
		exists, err := clients[1].Exists(ctx, key).Result()
		if err != nil {
			t.Fatalf("waiting for the Redis quota to expire: %v", err)
		}
		if exists == 0 {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	createdOrder(t, reserveCampaign(client, servers[1], campaign.ID, campaignBuyer, "campaign"))
	assertOrderCount(t, db, campaignBuyer, 1)
	assertStock(t, db, campaignSKU, 1, 1)

	// Simulate a lost/quarantined Redis connection on only the first instance.
	if err := clients[0].Close(); err != nil {
		t.Fatal(err)
	}
	got := reserve(client, servers[0], buyer, items, "first")
	expectResponse(t, got, http.StatusOK, "")
	var replay order.Reservation
	if err := json.Unmarshal([]byte(got.body), &replay); err != nil || replay.ID != first.ID || replay.Status != order.Confirmed {
		t.Fatalf("expected same order during Redis failure: order=%+v, err=%v", replay, err)
	}
	assertOrderCount(t, db, buyer, 2)
	assertStock(t, db, skus[0], 8, 1, 1)
	t.Log("window expired and admitted campaign order; unavailable Redis connection still returned the original idempotent order")
}

func assertRateLimited(t *testing.T, got response) {
	t.Helper()
	expectResponse(t, got, http.StatusTooManyRequests, "order_rate_limited")
	seconds, err := strconv.Atoi(got.retryAfter)
	if err != nil || seconds <= 0 || seconds > 4 {
		t.Fatalf("invalid Retry-After: %q", got.retryAfter)
	}
}
