package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	reservationRoute       = "/campaigns/:id/orders"
	reservationErrorKey    = "reservation-error"
	reservationMetricsPath = "/internal/metrics/reservations"
)

type reservationOutcome uint8

const (
	reservationCreated reservationOutcome = iota
	reservationReplayed
	reservationSoldOut
	reservationBusy
	reservationRateLimited
	reservationAddressLimited
	reservationVisitorLimited
	reservationGuardUnavailable
	reservationRejected
	reservationServiceError
	reservationCanceled
	reservationOther
	reservationOutcomeCount
)

var reservationOutcomeNames = [reservationOutcomeCount]string{
	"created", "replayed", "stock_unavailable", "order_busy", "order_rate_limited",
	"visitor_address_limited", "visitor_write_limited", "visitor_guard_unavailable",
	"other_rejection", "service_error", "canceled", "other",
}

const reservationBucketCount = 8

var reservationUpperMS = [reservationBucketCount - 1]int{5, 20, 50, 100, 250, 1000, 5000}

// Counts and latency buckets describe the same completed requests, even when
// a snapshot races with writers. The lock never spans any request or I/O.
type reservationMetrics struct {
	mu       sync.Mutex
	outcomes [reservationOutcomeCount]uint64
	latency  [reservationBucketCount]uint64
}

func isReservationRequest(c *gin.Context) bool {
	return c.Request.Method == http.MethodPost && c.FullPath() == reservationRoute
}

func (m *reservationMetrics) observe(c *gin.Context) {
	if !isReservationRequest(c) {
		c.Next()
		return
	}
	started := time.Now()
	c.Next() // Includes recovery, group-level IP admission, and the handler.
	m.record(classifyReservation(c), time.Since(started))
}

func classifyReservation(c *gin.Context) reservationOutcome {
	// Gin defaults the writer to 200 even when a canceled request aborts
	// before writing anything. That is not an idempotent replay.
	if !c.Writer.Written() {
		if c.Request.Context().Err() != nil {
			return reservationCanceled
		}
		return reservationOther
	}
	switch c.GetString(reservationErrorKey) {
	case "stock_unavailable":
		return reservationSoldOut
	case "order_busy":
		return reservationBusy
	case "order_rate_limited":
		return reservationRateLimited
	case "visitor_address_limited":
		return reservationAddressLimited
	case "visitor_write_limited":
		return reservationVisitorLimited
	case "visitor_guard_unavailable":
		return reservationGuardUnavailable
	}
	status := c.Writer.Status()
	switch {
	case status == http.StatusCreated:
		return reservationCreated
	case status == http.StatusOK:
		return reservationReplayed
	case status >= 500:
		return reservationServiceError
	case status >= 400:
		return reservationRejected
	default:
		return reservationOther
	}
}

func (m *reservationMetrics) record(outcome reservationOutcome, elapsed time.Duration) {
	bucket := len(reservationUpperMS)
	for i, upper := range reservationUpperMS {
		if elapsed <= time.Duration(upper)*time.Millisecond {
			bucket = i
			break
		}
	}
	m.mu.Lock()
	m.outcomes[outcome]++
	m.latency[bucket]++
	m.mu.Unlock()
}

func (m *reservationMetrics) read(c *gin.Context) {
	// Trust the TCP peer, never a forwarded IP or request header.
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Unmap().IsLoopback() {
		c.Status(http.StatusNotFound)
		return
	}
	m.mu.Lock()
	outcomes, latency := m.outcomes, m.latency
	m.mu.Unlock()
	counts := make(map[string]uint64, len(outcomes))
	var total uint64
	for i, count := range outcomes {
		counts[reservationOutcomeNames[i]] = count
		total += count
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"requests": total, "outcomes": counts,
		"latency_upper_ms": reservationUpperMS, "latency_counts": latency,
	})
}
