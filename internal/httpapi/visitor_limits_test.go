package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"flashsale/internal/ratelimit"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
)

func TestVisitorLimitsAcrossInstances(t *testing.T) {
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
	if err := first.Ping(t.Context()).Err(); err != nil {
		t.Fatal(err)
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(random[:8]) + ":"
	const origin = "https://flashsale.example"
	visitors, err := NewVisitorSessions(origin, hex.EncodeToString(random[:]))
	if err != nil {
		t.Fatal(err)
	}
	makeRouter := func(client *redis.Client) *gin.Engine {
		return New(nil, Config{
			Visitors: visitors,
			VisitorLimits: VisitorLimits{
				Address: ratelimit.NewKeyedRedis(client, "test:visitor:address:"+suffix, 4, 2*time.Second),
				Write:   ratelimit.NewKeyedRedis(client, "test:visitor:write:"+suffix, 2, 2*time.Second),
			},
			Ready: func(ctx context.Context) error { return client.Ping(ctx).Err() },
		})
	}
	a, b := makeRouter(first), makeRouter(second)
	const proxy = "10.7.0.2"
	if err := b.SetTrustedProxies([]string{proxy}); err != nil {
		t.Fatal(err)
	}
	call := func(server *gin.Engine, method, path, peer, forwarded, token string, code int, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = peer
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Forwarded-For", "198.51.100.179") // Never a configuration input.
		if forwarded != "" {
			r.Header.Set(ClientIPHeader, forwarded)
		}
		if token != "" {
			r.AddCookie(&http.Cookie{Name: visitors.cookieName, Value: token})
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != code || !strings.Contains(w.Body.String(), body) {
			t.Fatalf("%s %s from %s: want %d %q, got %d %s", method, path, peer, code, body, w.Code, w.Body.String())
		}
		if (code == 429 || (code == 503 && path != "/readyz")) && (w.Header().Get("Retry-After") == "" || w.Header().Get("Cache-Control") != "no-store") {
			t.Fatalf("quota rejection headers = %v", w.Header())
		}
		return w
	}
	const peer = "203.0.113.1:4000"
	for i := range 4 {
		call([]*gin.Engine{a, b}[i%2], "POST", "/session", peer, fmt.Sprintf("198.51.100.%d", i), "", 200, "visitor")
	}
	call(b, "GET", "/campaigns/nope", "203.0.113.1:4001", "198.51.100.42", "", 429, "visitor_address_limited")
	call(b, "GET", "/campaigns/nope", proxy+":4000", "203.0.113.1", "", 429, "visitor_address_limited")
	call(b, "GET", "/campaigns/nope", proxy+":4000", "203.0.113.2", "", 400, "invalid_campaign_id")
	call(a, "GET", "/healthz", peer, "", "", 200, "ok")
	call(a, "GET", "/", peer, "", "", 200, "<html")
	call(a, "GET", "/readyz", peer, "", "", 200, "ready")

	for i := range 4 {
		call(a, "GET", "/campaigns/nope", fmt.Sprintf("[2001:db8:1234:56::%d]:4000", i+1), "", "", 400, "invalid_campaign_id")
	}
	call(b, "GET", "/campaigns/nope", "[2001:db8:1234:56::abcd]:4000", "", "", 429, "visitor_address_limited")
	call(b, "GET", "/campaigns/nope", "[2001:db8:1234:57::abcd]:4000", "", "", 400, "invalid_campaign_id")

	token := visitors.encode(guestNamespace|10, time.Now().Add(time.Hour))
	other := visitors.encode(guestNamespace|11, time.Now().Add(time.Hour))
	call(a, "POST", "/campaigns/nope/orders", "203.0.113.3:1", "", token, 400, "invalid_campaign_id")
	call(b, "POST", "/orders/nope/confirm", "203.0.113.4:1", "", token, 400, "invalid_order_id")
	call(b, "POST", "/orders/nope/confirm", "203.0.113.4:1", "", token, 429, "visitor_write_limited")
	call(b, "POST", "/orders/nope/confirm", "203.0.113.4:1", "", other, 400, "invalid_order_id")

	// Let the Redis TTL run out, rather than deleting counters manually.
	select {
	case <-time.After(2100 * time.Millisecond):
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	call(a, "GET", "/campaigns/nope", peer, "", "", 400, "invalid_campaign_id")
	call(a, "POST", "/orders/nope/confirm", peer, "", token, 400, "invalid_order_id")
	_ = first.Close()
	call(a, "GET", "/readyz", peer, "", "", 503, "not_ready")
	call(a, "GET", "/healthz", peer, "", "", 200, "ok")
	call(a, "GET", "/campaigns/nope", peer, "", "", 503, "visitor_guard_unavailable")
	call(b, "GET", "/readyz", peer, "", "", 200, "ready")
}
