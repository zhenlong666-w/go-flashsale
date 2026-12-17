package httpapi

import (
	"context"
	"net/http"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func registerCheckout(api *gin.RouterGroup, service *order.CheckoutService, read, write, limit, admit gin.HandlerFunc) {
	api.GET("/checkout/orders", read, func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		rows, err := service.Recent(ctx, c.GetUint64(visitorBuyerKey))
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(http.StatusOK, rows)
	})
	api.POST("/checkout/orders", write, limit, admit, func(c *gin.Context) {
		keys := c.Request.Header.Values("Idempotency-Key")
		if len(keys) != 1 || keys[0] == "" {
			fail(c, http.StatusBadRequest, "invalid_idempotency_key")
			return
		}
		var body struct {
			Items []order.CartLine `json:"items"`
		}
		if !bindStrictBody(c, &body) {
			fail(c, http.StatusBadRequest, "invalid_request")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		result, replay, err := service.Submit(ctx, c.GetUint64(visitorBuyerKey), body.Items, keys[0])
		if err != nil {
			handleError(c, err)
			return
		}
		status := http.StatusCreated
		if replay {
			status = http.StatusOK
		}
		c.JSON(status, result)
	})
}
