package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"flashsale/internal/accounts"
	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func bindStrictBody(c *gin.Context, value any) bool {
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	d.DisallowUnknownFields()
	return d.Decode(value) == nil && errors.Is(d.Decode(new(any)), io.EOF)
}

func (a *accountAPI) requireMerchant(write bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if write && !a.visitor.sameOrigin(c) {
			return
		}
		token, _ := a.token(c.Request)
		account, err := a.current(c, token)
		if err != nil {
			c.Abort()
			accountError(c, err)
			return
		}
		if !matchesStorefrontScope(c, account.BuyerID()) {
			return
		}
		if account.Role != accounts.RoleMerchant {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "merchant_role_required"})
			return
		}
		c.Set("merchant_account", account)
		c.Set(visitorBuyerKey, account.BuyerID()) // shared write-limiter key, not the ownership ID
		c.Next()
	}
}

func (a *accountAPI) registerMerchant(r *gin.RouterGroup, service *order.MerchantService, limiter gin.HandlerFunc, checkoutEnabled bool) {
	group := r.Group("/merchant")
	owner := func(c *gin.Context) uint64 { return c.MustGet("merchant_account").(accounts.Account).ID }
	read, write := a.requireMerchant(false), a.requireMerchant(true)
	run := func(status int, f func(*gin.Context, context.Context) (any, error)) gin.HandlerFunc {
		return func(c *gin.Context) {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
			defer cancel()
			result, err := f(c, ctx)
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(status, result)
		}
	}
	group.GET("/products", read, run(http.StatusOK, func(c *gin.Context, ctx context.Context) (any, error) {
		return service.Products(ctx, owner(c))
	}))
	group.GET("/orders", read, run(http.StatusOK, func(c *gin.Context, ctx context.Context) (any, error) {
		return service.Orders(ctx, owner(c))
	}))
	if checkoutEnabled {
		group.GET("/checkout-orders", read, run(http.StatusOK, func(c *gin.Context, ctx context.Context) (any, error) {
			query, ok := checkoutQuery(c)
			if !ok {
				return nil, order.ErrInvalidOrder
			}
			rows, next, err := service.Checkouts(ctx, owner(c), query)
			if err == nil && next != 0 {
				c.Header("X-Checkout-Next-Before", strconv.FormatUint(next, 10))
			}
			return rows, err
		}))
	}
	group.POST("/products", write, limiter, run(http.StatusCreated, func(c *gin.Context, ctx context.Context) (any, error) {
		var req order.MerchantProductRequest
		if !bindStrictBody(c, &req) {
			return nil, order.ErrInvalidOrder
		}
		return service.Publish(ctx, owner(c), req)
	}))
	group.POST("/products/:sku/restocks", write, limiter, func(c *gin.Context) {
		keys := c.Request.Header.Values("Idempotency-Key")
		if len(keys) != 1 || keys[0] == "" {
			fail(c, http.StatusBadRequest, "invalid_idempotency_key")
			return
		}
		var req struct {
			Quantity int64 `json:"quantity"`
		}
		if !bindStrictBody(c, &req) {
			fail(c, http.StatusBadRequest, "invalid_request")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		receipt, replay, err := service.Restock(ctx, owner(c), c.Param("sku"), req.Quantity, keys[0])
		if err != nil {
			handleError(c, err)
			return
		}
		status := http.StatusCreated
		if replay {
			status = http.StatusOK
		}
		c.JSON(status, receipt)
	})
	group.PUT("/products/:sku/listing", write, limiter, run(http.StatusOK, func(c *gin.Context, ctx context.Context) (any, error) {
		var req order.MerchantListingRequest
		if !bindStrictBody(c, &req) {
			return nil, order.ErrInvalidOrder
		}
		return service.SetListing(ctx, owner(c), c.Param("sku"), req)
	}))
	group.PUT("/products/:sku/price", write, limiter, run(http.StatusOK, func(c *gin.Context, ctx context.Context) (any, error) {
		var req order.MerchantPriceRequest
		if !bindStrictBody(c, &req) {
			return nil, order.ErrInvalidOrder
		}
		return service.SetPrice(ctx, owner(c), c.Param("sku"), req)
	}))
	group.POST("/products/:sku/campaigns", write, limiter, run(http.StatusCreated, func(c *gin.Context, ctx context.Context) (any, error) {
		var req order.MerchantRoundRequest
		if !bindStrictBody(c, &req) {
			return nil, order.ErrInvalidOrder
		}
		return service.OpenRound(ctx, owner(c), c.Param("sku"), req)
	}))
}
