package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func TestVisitorTokenVerification(t *testing.T) {
	key := strings.Repeat("01", 32)
	origin := "https://demo.example.com"
	sessions, err := NewVisitorSessions(origin, key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	buyerID := guestNamespace | 42
	token := sessions.encode(buyerID, now.Add(time.Second))
	if got := sessions.decode(token, now); got != buyerID {
		t.Fatalf("decode: got buyer %d", got)
	}
	if got := sessions.decode(token, now.Add(time.Second)); got != 0 {
		t.Fatal("expired token accepted")
	}
	if got := sessions.decode(sessions.encode(42, now.Add(time.Hour)), now); got != 0 {
		t.Fatal("local buyer ID accepted as a visitor")
	}
	raw, err := tokenEncoding.DecodeString(token)
	if err != nil {
		t.Fatal(err)
	}
	raw[7] ^= 1 // Modify the buyer without a new signature.
	if got := sessions.decode(tokenEncoding.EncodeToString(raw), now); got != 0 {
		t.Fatal("tampered token accepted")
	}
	other, err := NewVisitorSessions("https://other.example.com", key)
	if err != nil || other.decode(token, now) != 0 {
		t.Fatal("another origin must not accept this token")
	}
	rotated, err := NewVisitorSessions(origin, strings.Repeat("02", 32))
	if err != nil || rotated.decode(token, now) != 0 {
		t.Fatal("rotated key must not accept this token")
	}
	for _, bad := range []string{"http://demo.example.com", "https://demo.example.com/", "https://demo.example.com:443", "https://demo.example.com?x=1"} {
		if _, err := NewVisitorSessions(bad, key); err == nil {
			t.Errorf("invalid origin accepted: %s", bad)
		}
	}
	if _, err := NewVisitorSessions(origin, "not-a-key"); err == nil {
		t.Fatal("invalid signing key accepted")
	}
}

func TestVisitorCookieAndProtectedRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const origin = "https://demo.example.com"
	sessions, err := NewVisitorSessions(origin, strings.Repeat("01", 32))
	if err != nil {
		t.Fatal(err)
	}
	router := New(order.NewService(nil), Config{Visitors: sessions})
	send := func(method, path, requestOrigin string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, origin+path, nil)
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if got := send("POST", "/session", ""); got.Code != 403 {
		t.Fatalf("missing Origin: %d", got.Code)
	}
	issue := send("POST", "/session", origin)
	cookies := issue.Result().Cookies()
	if issue.Code != 200 || len(cookies) != 1 || issue.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("bootstrap: status=%d cookies=%d", issue.Code, len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != "__Host-flashsale_visitor" || !cookie.Secure || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Domain != "" || cookie.Path != "/" || cookie.MaxAge <= 0 {
		t.Fatal("insecure session cookie attributes")
	}
	if repeat := send("POST", "/session", origin, cookie); repeat.Code != 200 || repeat.Body.String() != issue.Body.String() || repeat.Header().Get("Set-Cookie") != "" {
		t.Fatal("valid session changed when bootstrapping again")
	}
	if got := send("POST", "/orders/1/confirm", "https://other.example.com", cookie); got.Code != 403 {
		t.Fatalf("cross-origin confirmation: %d", got.Code)
	}
	if got := send("GET", "/orders", ""); got.Code != 401 || got.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("anonymous list: %d", got.Code)
	}
	if got := send("GET", "/orders/1", "", cookie, cookie); got.Code != 401 {
		t.Fatalf("ambiguous cookies: %d", got.Code)
	}
	expired := &http.Cookie{Name: cookie.Name, Value: sessions.encode(guestNamespace|42, time.Now().Add(-time.Second))}
	if got := send("GET", "/orders/1", "", expired); got.Code != 401 {
		t.Fatalf("expired cookie: %d", got.Code)
	}
	forged := &http.Cookie{Name: cookie.Name, Value: strings.Repeat("A", len(cookie.Value))}
	if got := send("POST", "/orders/1/confirm", origin, forged); got.Code != 401 {
		t.Fatalf("forged cookie: %d", got.Code)
	}
	for _, route := range [][2]string{{"POST", "/campaigns"}, {"POST", "/orders"}, {"GET", "/inventory/KEYBOARD"}} {
		if got := send(route[0], route[1], origin, cookie); got.Code != 404 {
			t.Errorf("local route %s %s is exposed: %d", route[0], route[1], got.Code)
		}
	}
}
