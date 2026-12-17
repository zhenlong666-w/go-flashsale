package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

type Admission struct {
	MaxInFlight int
	RateLimiter OrderRateLimiter
}

type Config struct {
	Accounts      AccountConfig
	Merchant      *order.MerchantService
	Checkout      *order.CheckoutService
	Admission     Admission
	Visitors      *VisitorSessions // nil selects trusted local mode
	VisitorLimits VisitorLimits
	Ready         func(context.Context) error
}

func New(service *order.Service, config Config) *gin.Engine {
	visitors := config.Visitors
	protectedRead, protectedWrite := visitors.require(false), visitors.require(true)
	router := gin.New()
	metrics := &reservationMetrics{}
	router.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipPaths: []string{"/healthz", "/readyz", reservationMetricsPath}}),
		metrics.observe, gin.Recovery())
	_ = router.SetTrustedProxies(nil)
	router.RemoteIPHeaders = []string{ClientIPHeader}
	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	router.GET("/readyz", readiness(config.Ready))
	router.GET(reservationMetricsPath, metrics.read)
	registerStorefrontPages(router)
	api := router.Group("/")
	visitorWrite := limitVisitor(nil, visitorRateKey, "visitor_write_limited")
	if visitors != nil {
		api.Use(limitVisitor(config.VisitorLimits.Address, addressRateKey, "visitor_address_limited"))
		visitorWrite = limitVisitor(config.VisitorLimits.Write, visitorRateKey, "visitor_write_limited")
	}
	checkoutFeature := func(c *gin.Context) {
		if visitors != nil && config.Checkout != nil {
			c.Header("X-Storefront-Checkout", "1")
		}
	}
	if visitors != nil && config.Accounts.Service != nil {
		auth := newAccountAPI(visitors, config.Accounts)
		auth.register(api)
		if config.Merchant != nil {
			auth.registerMerchant(api, config.Merchant, visitorWrite, config.Checkout != nil)
		}
		api.POST("/session", checkoutFeature, auth.bootstrap)
		protectedRead, protectedWrite = auth.requireBuyer(false), auth.requireBuyer(true)
	} else {
		api.POST("/session", checkoutFeature, visitors.bootstrap)
	}
	registerStorefrontAPI(api, service, protectedRead)
	admitOrder := orderAdmission(config.Admission.MaxInFlight)
	limitOrder := limitOrderRate(config.Admission.RateLimiter, visitors != nil)
	if visitors != nil && config.Checkout != nil {
		registerCheckout(api, config.Checkout, protectedRead, protectedWrite, visitorWrite, admitOrder, limitOrder)
	}
	if visitors == nil {
		api.POST("/orders", admitOrder, limitOrder, func(c *gin.Context) {
			var req order.Request
			if !bindBody(c, &req) {
				return
			}
			respondOrder(c, func(ctx context.Context, key string) (order.Reservation, bool, error) {
				return service.Reserve(ctx, req, key)
			})
		})
		api.POST("/campaigns", func(c *gin.Context) {
			var req order.CampaignRequest
			if !bindBody(c, &req) {
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			defer cancel()
			campaign, err := service.CreateCampaign(ctx, req)
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(http.StatusCreated, campaign)
		})
	}
	api.GET("/campaigns/:id", func(c *gin.Context) {
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			fail(c, http.StatusBadRequest, "invalid_campaign_id")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		campaign, err := service.GetCampaign(ctx, id)
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(http.StatusOK, campaign)
	})
	api.POST(reservationRoute, protectedWrite, visitorWrite, admitOrder, limitOrder, func(c *gin.Context) {
		var req struct {
			BuyerID uint64 `json:"buyer_id"`
		}
		id, err := strconv.ParseUint(c.Param("id"), 10, 64)
		if err != nil || id == 0 {
			fail(c, http.StatusBadRequest, "invalid_campaign_id")
			return
		}
		buyer := c.GetUint64(visitorBuyerKey)
		if visitors == nil {
			if !bindBody(c, &req) {
				return
			}
			buyer = req.BuyerID
		}
		respondOrder(c, func(ctx context.Context, key string) (order.Reservation, bool, error) {
			return service.ReserveCampaign(ctx, id, buyer, key)
		})
	})
	orderByID := func(action func(context.Context, uint64, uint64) (order.Reservation, error)) gin.HandlerFunc {
		return func(c *gin.Context) {
			id, err := strconv.ParseUint(c.Param("id"), 10, 64)
			if err != nil || id == 0 {
				fail(c, http.StatusBadRequest, "invalid_order_id")
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			defer cancel()
			res, err := action(ctx, id, c.GetUint64(visitorBuyerKey))
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(http.StatusOK, res)
		}
	}
	api.GET("/orders/:id", protectedRead, orderByID(service.Get))
	api.POST("/orders/:id/confirm", protectedWrite, visitorWrite, orderByID(service.Confirm))
	if visitors == nil {
		api.GET("/inventory/:sku", func(c *gin.Context) {
			ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
			defer cancel()
			stock, err := service.Inventory(ctx, c.Param("sku"))
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(http.StatusOK, stock)
		})
	}
	return router
}

func bindBody(c *gin.Context, req any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	if err := c.ShouldBindJSON(req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(c, http.StatusRequestEntityTooLarge, "body_too_large")
		} else {
			fail(c, http.StatusBadRequest, "invalid_request")
		}
		return false
	}
	return true
}

func respondOrder(c *gin.Context, reserve func(context.Context, string) (order.Reservation, bool, error)) {
	keys := c.Request.Header.Values("Idempotency-Key")
	var key string
	if len(keys) != 0 {
		if len(keys) != 1 || keys[0] == "" {
			fail(c, http.StatusBadRequest, "invalid_idempotency_key")
			return
		}
		key = keys[0]
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	reservation, replay, err := reserve(ctx, key)
	if err != nil {
		handleError(c, err)
		return
	}
	if replay {
		c.JSON(http.StatusOK, reservation)
		return
	}
	c.JSON(http.StatusCreated, reservation)
}

func handleError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, order.ErrInvalidOrder):
		fail(c, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, order.ErrMerchantProduct):
		fail(c, http.StatusNotFound, "merchant_product_not_found")
	case errors.Is(err, order.ErrMerchantLimit):
		fail(c, http.StatusConflict, "merchant_catalog_limit")
	case errors.Is(err, order.ErrMerchantRegularProduct):
		fail(c, http.StatusConflict, "merchant_regular_product")
	case errors.Is(err, order.ErrMerchantFlashSaleProduct):
		fail(c, http.StatusConflict, "merchant_flash_sale_product")
	case errors.Is(err, order.ErrMerchantListingNotEditable):
		fail(c, http.StatusConflict, "merchant_listing_not_editable")
	case errors.Is(err, order.ErrMerchantPriceNotEditable):
		fail(c, http.StatusConflict, "merchant_price_not_editable")
	case errors.Is(err, order.ErrMerchantCampaign):
		fail(c, http.StatusConflict, "merchant_campaign_busy")
	case errors.Is(err, order.ErrCheckoutSKU):
		fail(c, http.StatusConflict, "checkout_sku_unavailable")
	case errors.Is(err, order.ErrCheckoutNotShipped):
		fail(c, http.StatusConflict, "checkout_not_shipped")
	case errors.Is(err, order.ErrCheckoutNotCancellable):
		fail(c, http.StatusConflict, "checkout_not_cancellable")
	case errors.Is(err, order.ErrPriceChanged):
		fail(c, http.StatusConflict, "price_changed")
	case errors.Is(err, order.ErrOutOfStock):
		fail(c, http.StatusConflict, "stock_unavailable")
	case errors.Is(err, order.ErrIdempotencyConflict):
		fail(c, http.StatusConflict, "idempotency_conflict")
	case errors.Is(err, order.ErrCampaignNotFound):
		fail(c, http.StatusNotFound, "campaign_not_found")
	case errors.Is(err, order.ErrCampaignInactive):
		fail(c, http.StatusConflict, "campaign_inactive")
	case errors.Is(err, order.ErrCampaignSKU):
		fail(c, http.StatusConflict, "sku_not_campaign_stock")
	case errors.Is(err, order.ErrCampaignBuyerLimit):
		fail(c, http.StatusConflict, "campaign_buyer_limit")
	case errors.Is(err, order.ErrOrderExpired):
		fail(c, http.StatusConflict, "order_expired")
	case errors.Is(err, order.ErrOrderNotFound):
		fail(c, http.StatusNotFound, "order_not_found")
	case errors.Is(err, order.ErrNotFound):
		fail(c, http.StatusNotFound, "sku_not_found")
	case errors.Is(err, context.DeadlineExceeded):
		fail(c, http.StatusServiceUnavailable, "database_timeout")
	case errors.Is(err, context.Canceled):
		c.Status(http.StatusServiceUnavailable)
	default:
		slog.Error("request failed", "error", err)
		fail(c, http.StatusInternalServerError, "internal_error")
	}
}

func fail(c *gin.Context, status int, code string) {
	if isReservationRequest(c) {
		c.Set(reservationErrorKey, code)
	}
	c.JSON(status, gin.H{"error": code})
}
