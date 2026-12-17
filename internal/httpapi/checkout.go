package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func registerCheckout(api *gin.RouterGroup, service *order.CheckoutService, read, write, limit, admit, limitOrder gin.HandlerFunc) {
	api.GET("/checkout/orders", read, func(c *gin.Context) {
		query, ok := checkoutQuery(c)
		if !ok {
			fail(c, http.StatusBadRequest, "invalid_request")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		rows, next, err := service.List(ctx, c.GetUint64(visitorBuyerKey), query)
		if err != nil {
			handleError(c, err)
			return
		}
		if next != 0 {
			c.Header("X-Checkout-Next-Before", strconv.FormatUint(next, 10))
		}
		c.JSON(http.StatusOK, rows)
	})
	withCheckoutID := func(apply func(context.Context, uint64, uint64) (order.CheckoutOrder, error)) gin.HandlerFunc {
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
	api.GET("/checkout/orders/:id", read, withCheckoutID(service.Get))
	api.POST("/checkout/orders/:id/receive", write, limit, withCheckoutID(service.Receive))
	api.POST("/checkout/orders/:id/cancel", write, limit, withCheckoutID(service.Cancel))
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

func checkoutQuery(c *gin.Context) (order.CheckoutQuery, bool) {
	params, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil {
		return order.CheckoutQuery{}, false
	}
	var query order.CheckoutQuery
	for name, values := range params {
		if len(values) != 1 || values[0] == "" {
			return order.CheckoutQuery{}, false
		}
		switch name {
		case "status":
			query.Status = order.CheckoutStatus(values[0])
		case "before":
			before, err := strconv.ParseUint(values[0], 10, 64)
			if err != nil || before == 0 {
				return order.CheckoutQuery{}, false
			}
			query.Before = before
		case "limit":
			limit, err := strconv.Atoi(values[0])
			if err != nil || limit < 1 || limit > order.MaxCheckoutPage {
				return order.CheckoutQuery{}, false
			}
			query.Limit = limit
		default:
			return order.CheckoutQuery{}, false
		}
	}
	return query, true
}
