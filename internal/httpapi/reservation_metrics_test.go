package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

type reservationSnapshot struct {
	Requests uint64            `json:"requests"`
	Outcomes map[string]uint64 `json:"outcomes"`
	UpperMS  []int             `json:"latency_upper_ms"`
	Latency  []uint64          `json:"latency_counts"`
}

func reservationRequest(router http.Handler, method, path, peer string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.RemoteAddr = peer
	r.Header.Set(ClientIPHeader, "127.0.0.1")
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func readReservationSnapshot(t *testing.T, router http.Handler, peer string) reservationSnapshot {
	t.Helper()
	w := reservationRequest(router, http.MethodGet, reservationMetricsPath, peer)
	var snapshot reservationSnapshot
	if err := json.Unmarshal(w.Body.Bytes(), &snapshot); err != nil || w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("internal snapshot status=%d headers=%v body=%s err=%v", w.Code, w.Header(), w.Body, err)
	}
	var requests, buckets uint64
	for _, count := range snapshot.Outcomes {
		requests += count
	}
	for _, count := range snapshot.Latency {
		buckets += count
	}
	if requests != snapshot.Requests || buckets != snapshot.Requests || len(snapshot.Outcomes) != int(reservationOutcomeCount) ||
		!reflect.DeepEqual(snapshot.UpperMS, reservationUpperMS[:]) || len(snapshot.Latency) != reservationBucketCount {
		t.Fatalf("inconsistent snapshot: %+v", snapshot)
	}
	return snapshot
}

type reservationTestVisitorQuota struct {
	delay time.Duration
	err   error
}

func (q reservationTestVisitorQuota) RetryAfter(context.Context, string) (time.Duration, error) {
	return q.delay, q.err
}

func TestReservationMetricsObserveGroupRejectionsAndDenyRemoteReads(t *testing.T) {
	gin.SetMode(gin.TestMode)
	visitors, err := NewVisitorSessions("https://shop.example", strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	const peer = "10.7.0.2:4000"
	for _, tc := range []struct {
		name   string
		quota  reservationTestVisitorQuota
		status int
	}{
		{"visitor_address_limited", reservationTestVisitorQuota{delay: time.Second}, 429},
		{"visitor_guard_unavailable", reservationTestVisitorQuota{err: errors.New("test Redis outage")}, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := New(nil, Config{Visitors: visitors, VisitorLimits: VisitorLimits{Address: tc.quota}})
			if err := router.SetTrustedProxies([]string{"10.7.0.2"}); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{"/campaigns/7654321/orders", "/session"} {
				if got := reservationRequest(router, http.MethodPost, path, peer); got.Code != tc.status || !strings.Contains(got.Body.String(), tc.name) {
					t.Fatalf("%s: status=%d body=%s", path, got.Code, got.Body)
				}
			}
			if got := reservationRequest(router, http.MethodGet, reservationMetricsPath, peer); got.Code != 404 {
				t.Fatalf("remote peer with loopback forwarding headers got %d body=%s", got.Code, got.Body)
			}
			for _, local := range []string{"127.0.0.1:1234", "[::1]:1234"} {
				snapshot := readReservationSnapshot(t, router, local)
				if snapshot.Requests != 1 || snapshot.Outcomes[tc.name] != 1 {
					t.Fatalf("only the reservation should be counted: %+v", snapshot)
				}
			}
		})
	}
}

func TestReservationMetricsCountsCompletedOutcomes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	metrics := &reservationMetrics{}
	router := gin.New()
	router.Use(metrics.observe, gin.RecoveryWithWriter(io.Discard))
	router.GET(reservationMetricsPath, metrics.read)
	router.POST(reservationRoute, func(c *gin.Context) {
		switch c.Param("id") {
		case "created":
			c.JSON(http.StatusCreated, gin.H{})
		case "replay":
			c.JSON(http.StatusOK, gin.H{})
		case "cancel":
			ctx, cancel := context.WithCancel(c.Request.Context())
			cancel()
			c.Request = c.Request.WithContext(ctx)
			c.Abort()
		case "rejected":
			fail(c, http.StatusConflict, "campaign_inactive")
		case "panic":
			panic("test panic")
		}
	})
	const peer = "127.0.0.1:1234"
	for id, outcome := range map[string]string{
		"created": "created", "replay": "replayed", "cancel": "canceled", "rejected": "other_rejection", "panic": "service_error",
	} {
		reservationRequest(router, http.MethodPost, "/campaigns/"+id+"/orders", peer)
		if got := readReservationSnapshot(t, router, peer).Outcomes[outcome]; got != 1 {
			t.Fatalf("outcome %s count = %d, want 1", outcome, got)
		}
	}
}

func TestReservationMetricsConcurrentSnapshotAndLatencyBounds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	metrics := &reservationMetrics{}
	router := gin.New()
	router.GET(reservationMetricsPath, metrics.read)
	const workers, iterations = 12, 100
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range iterations {
				metrics.record(reservationCreated, 5*time.Millisecond)
				metrics.record(reservationSoldOut, 5*time.Millisecond+time.Nanosecond)
				metrics.record(reservationBusy, 5*time.Second+time.Nanosecond)
			}
		})
	}
	const peer = "127.0.0.1:1234"
	for range 32 {
		readReservationSnapshot(t, router, peer)
	}
	wg.Wait()
	snapshot := readReservationSnapshot(t, router, peer)
	want := []uint64{workers * iterations, workers * iterations, 0, 0, 0, 0, 0, workers * iterations}
	if !reflect.DeepEqual(snapshot.Latency, want) || snapshot.Requests != 3*workers*iterations {
		t.Fatalf("wrong buckets, lost or double counted requests: %+v", snapshot)
	}
}
