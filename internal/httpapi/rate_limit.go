package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

type OrderRateLimiter interface {
	RetryAfter(context.Context) (time.Duration, error)
}

func limitOrderRate(limiter OrderRateLimiter, required bool) gin.HandlerFunc {
	if limiter == nil {
		return func(c *gin.Context) { c.Next() }
	}
	var nextWarning atomic.Int64
	return func(c *gin.Context) {
		request := c.Request.Context()
		ctx, cancel := context.WithTimeout(request, 150*time.Millisecond)
		delay, err := limiter.RetryAfter(ctx)
		cancel()
		if request.Err() != nil {
			c.Abort()
			return
		}
		if err != nil {
			if required {
				rejectQuota(c, http.StatusServiceUnavailable, "visitor_guard_unavailable", time.Second)
				return
			}
			// Do not take the store down when the shared quota is unavailable.
			// The per-process channel and database transaction still apply.
			now := time.Now()
			if next := nextWarning.Load(); now.UnixNano() >= next && nextWarning.CompareAndSwap(next, now.Add(time.Minute).UnixNano()) {
				slog.Warn("shared order rate limit unavailable; falling back to local admission", "error", err)
			}
			c.Next()
			return
		}
		if delay > 0 {
			rejectQuota(c, http.StatusTooManyRequests, "order_rate_limited", delay)
			return
		}
		c.Next()
	}
}
