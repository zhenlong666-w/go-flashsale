package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"flashsale/internal/order"
)

func TestStorefrontPageAndAssets(t *testing.T) {
	router := New(order.NewService(nil), Config{Admission: Admission{MaxInFlight: 16}})
	for _, tc := range []struct{ path, contentType, marker string }{
		{"/", "text/html", "闪购集"},
		{"/assets/store.css", "text/css", ".product-grid"},
		{"/assets/store.js", "text/javascript", "/products"},
		{"/assets/cart.mjs", "text/javascript", "export function buildCartGroups"},
		{"/assets/sellers.mjs", "text/javascript", "export function storeFromHash"},
		{"/healthz", "application/json", `"status":"ok"`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), tc.contentType) || !strings.Contains(w.Body.String(), tc.marker) {
				t.Fatalf("GET %s: status=%d content type=%q", tc.path, w.Code, w.Header().Get("Content-Type"))
			}
		})
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/assets/does-not-exist.js", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown asset: HTTP %d", w.Code)
	}
}
