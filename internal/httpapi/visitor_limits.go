package httpapi

import (
	"context"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
)

const ClientIPHeader = "X-Flashsale-Client-IP"

type KeyedRateLimiter interface {
	RetryAfter(context.Context, string) (time.Duration, error)
}

type VisitorLimits struct {
	Address KeyedRateLimiter
	Write   KeyedRateLimiter
}

func addressRateKey(c *gin.Context) string {
	ip, err := netip.ParseAddr(c.ClientIP())
	if err != nil {
		return "unknown"
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}

func visitorRateKey(c *gin.Context) string {
	return strconv.FormatUint(c.GetUint64(visitorBuyerKey), 10)
}

func limitVisitor(limiter KeyedRateLimiter, key func(*gin.Context) string, code string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if limiter == nil {
			c.Next()
			return
		}
		request := c.Request.Context()
		ctx, cancel := context.WithTimeout(request, 150*time.Millisecond)
		delay, err := limiter.RetryAfter(ctx, key(c))
		cancel()
		if request.Err() != nil {
			c.Abort()
			return
		}
		if err != nil {
			rejectQuota(c, http.StatusServiceUnavailable, "visitor_guard_unavailable", time.Second)
			return
		}
		if delay > 0 {
			rejectQuota(c, http.StatusTooManyRequests, code, delay)
			return
		}
		c.Next()
	}
}

func rejectQuota(c *gin.Context, status int, code string, delay time.Duration) {
	seconds := int64((delay + time.Second - 1) / time.Second)
	c.Header("Retry-After", strconv.FormatInt(seconds, 10))
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

func readiness(check func(context.Context) error) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		ctx, cancel := context.WithTimeout(c.Request.Context(), 750*time.Millisecond)
		defer cancel()
		if check == nil || check(ctx) != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "not_ready"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	}
}
