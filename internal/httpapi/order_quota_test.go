package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"flashsale/internal/order"
	"flashsale/internal/ratelimit"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func TestCheckoutAndFlashSaleShareOrderQuotaAcrossInstances(t *testing.T) {
	url := os.Getenv("REDIS_TEST_URL")
	if url == "" {
		t.Skip("set REDIS_TEST_URL to an isolated test Redis")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	first, second := redis.NewClient(opts), redis.NewClient(opts)
	t.Cleanup(func() { _ = first.Close(); _ = second.Close() })
	for _, client := range []*redis.Client{first, second} {
		if err := client.Ping(t.Context()).Err(); err != nil {
			t.Fatal(err)
		}
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	secret := hex.EncodeToString(random[:])
	const origin = "https://flashsale.example"
	visitors, err := NewVisitorSessions(origin, secret)
	if err != nil {
		t.Fatal(err)
	}
	makeRouter := func(client *redis.Client, key string) *gin.Engine {
		return New(nil, Config{
			Visitors: visitors,
			Checkout: order.NewCheckoutService(nil), // no business/DB access in this test
			Admission: Admission{
				MaxInFlight: 1,
				RateLimiter: ratelimit.NewRedis(client, key, 1, time.Minute),
			},
		})
	}
	call := func(t *testing.T, server *gin.Engine, path string, buyer uint64, want int, errorCode string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("Origin", origin)
		r.AddCookie(&http.Cookie{Name: visitors.cookieName, Value: visitors.encode(guestNamespace|buyer, time.Now().Add(time.Hour))})
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Body.String(), errorCode) {
			t.Fatalf("%s: want %d %s, got %d %s", path, want, errorCode, w.Code, w.Body.String())
		}
		if want == 429 && (w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("quota rejection headers: %v", w.Header())
		}
	}
	const campaign, checkout = "/campaigns/nope/orders", "/checkout/orders"
	for _, tc := range []struct {
		name, starts, next, allowedCode string
	}{
		{"checkout-then-flash-sale", checkout, campaign, "invalid_idempotency_key"},
		{"flash-sale-then-checkout", campaign, checkout, "invalid_campaign_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := "test:order-quota:" + secret + ":" + tc.name
			a, b := makeRouter(first, key), makeRouter(second, key)
			// The first request reaches validation; neither request makes a database call.
			call(t, a, tc.starts, 100, 400, tc.allowedCode)
			call(t, b, tc.next, 101, 429, "order_rate_limited")
		})
	}
}
