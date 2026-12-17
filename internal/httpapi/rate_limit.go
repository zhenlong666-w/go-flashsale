package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

type OrderRateLimiter interface {
	RetryAfter(context.Context) (time.Duration, error)
}

func limitOrderRate(limiter OrderRateLimiter) gin.HandlerFunc {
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
			seconds := int64((delay + time.Second - 1) / time.Second)
			c.Header("Retry-After", strconv.FormatInt(seconds, 10))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "order_rate_limited"})
			return
		}
		c.Next()
	}
}
