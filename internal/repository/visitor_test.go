package repository_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"flashsale/internal/httpapi"
	"flashsale/internal/order"
	"flashsale/internal/repository"
)

func TestVisitorOrderIsolation(t *testing.T) {
	// The request origin simulates the TLS proxy; the test servers share one cookie host.
	const origin = "http://127.0.0.1:18089"
	const key = "browser-shared-key"
	var configs [2]httpapi.Config
	for i := range configs {
		sessions, err := httpapi.NewVisitorSessions(origin, strings.Repeat("01", 32))
		if err != nil {
			t.Fatal(err)
		}
		configs[i].Visitors = sessions
	}
	db, _, servers := mysqlTestAPIWithConfig(t, configs)
	_, sku := campaignFixtures(t, db, 2)
	now := dbNow(t, db)
	campaign, err := order.NewService(repository.NewMySQL(db)).CreateCampaign(context.Background(), order.CampaignRequest{
		SKUID: sku, StartsAt: now.Add(-time.Minute), EndsAt: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}

	newClient := func() *http.Client {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
		t.Cleanup(client.CloseIdleConnections)
		return client
	}
	first, second := newClient(), newClient()
	send := func(client *http.Client, method, path, requestOrigin, body, idem string) response {
		req, err := http.NewRequest(method, path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		if requestOrigin != "" {
			req.Header.Set("Origin", requestOrigin)
		}
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return response{err: err}
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		return response{status: res.StatusCode, body: string(data), err: err}
	}
	for i, client := range []*http.Client{first, second} {
		expectResponse(t, send(client, "GET", servers[i]+"/orders", "", "", ""), 401, "visitor_session_required")
		expectResponse(t, send(client, "POST", servers[i]+"/session", origin, "", ""), 200, "")
	}
	path := fmt.Sprintf("/campaigns/%d/orders", campaign.ID)
	a := createdOrder(t, send(first, "POST", servers[1]+path, origin, `{"buyer_id":1001}`, key))
	b := createdOrder(t, send(second, "POST", servers[0]+path, origin, fmt.Sprintf(`{"buyer_id":%d}`, a.BuyerID), key))
	if a.BuyerID == b.BuyerID || a.BuyerID == 1001 || a.ID == b.ID {
		t.Fatal("visitor identity or idempotency not isolated")
	}
	assertStock(t, db, sku, 0, 2)
	expectResponse(t, send(first, "POST", servers[0]+path, origin, "", "another-key"), 409, "campaign_buyer_limit")
	list := send(second, "GET", fmt.Sprintf("%s/orders?buyer_id=%d", servers[1], a.BuyerID), "", "", "")
	expectResponse(t, list, 200, "")
	var orders []order.Reservation
	if err := json.Unmarshal([]byte(list.body), &orders); err != nil || len(orders) != 1 || orders[0].ID != b.ID {
		t.Fatalf("query must only return B's orders: %+v (%v)", orders, err)
	}
	detail := fmt.Sprintf("/orders/%d", a.ID)
	expectResponse(t, send(second, "GET", servers[0]+detail, "", "", ""), 404, "order_not_found")
	expectResponse(t, send(second, "POST", servers[1]+detail+"/confirm", origin, "", ""), 404, "order_not_found")
	expectResponse(t, send(first, "POST", servers[0]+detail+"/confirm", "https://other.example.com", "", ""), 403, "origin_not_allowed")
	assertStock(t, db, sku, 0, 2)
	expectResponse(t, send(first, "GET", servers[0]+detail, "", "", ""), 200, "")
	for _, server := range servers {
		expectResponse(t, send(first, "POST", server+detail+"/confirm", origin, "", ""), 200, "")
	}
	replay := send(first, "POST", servers[1]+path, origin, "", key)
	expectResponse(t, replay, 200, "")
	var same order.Reservation
	if err := json.Unmarshal([]byte(replay.body), &same); err != nil || same.ID != a.ID || same.Status != order.Confirmed {
		t.Fatalf("invalid idempotent replay: %+v (%v)", same, err)
	}
	assertStock(t, db, sku, 0, 1, 1)
	assertOrderCount(t, db, a.BuyerID, 1)
	assertOrderCount(t, db, b.BuyerID, 1)
}
