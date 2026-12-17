package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// orderAdmission protects each process, not the stock invariant. Different
// routes share this handler's slots; callers never queue on the channel.
func orderAdmission(capacity int) gin.HandlerFunc {
	if capacity <= 0 {
		return func(c *gin.Context) { c.Next() }
	}
	slots := make(chan struct{}, capacity)
	return func(c *gin.Context) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			c.Next()
		default:
			c.Header("Retry-After", "1")
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "order_busy"})
		}
	}
}
