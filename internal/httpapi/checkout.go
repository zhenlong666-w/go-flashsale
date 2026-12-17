package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func registerCheckout(api *gin.RouterGroup, service *order.CheckoutService, read, write, limit, admit, limitOrder gin.HandlerFunc) {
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
	action := func(apply func(context.Context, uint64, uint64) (order.CheckoutOrder, error)) gin.HandlerFunc {
		return func(c *gin.Context) {
			id, err := strconv.ParseUint(c.Param("id"), 10, 64)
			if err != nil || id == 0 {
				fail(c, http.StatusBadRequest, "invalid_request")
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
			defer cancel()
			result, err := apply(ctx, c.GetUint64(visitorBuyerKey), id)
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(http.StatusOK, result)
		}
	}
	api.POST("/checkout/orders/:id/receive", write, limit, action(service.Receive))
	api.POST("/checkout/orders/:id/cancel", write, limit, action(service.Cancel))
	api.POST("/checkout/orders", write, limit, admit, limitOrder, func(c *gin.Context) {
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
