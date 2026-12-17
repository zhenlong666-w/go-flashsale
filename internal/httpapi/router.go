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

func New(service *order.Service) *gin.Engine {
	router := gin.New()
	router.Use(gin.Logger(), gin.Recovery())
	router.GET("/healthz", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	router.POST("/orders", func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req order.Request
		if err := c.ShouldBindJSON(&req); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				fail(c, http.StatusRequestEntityTooLarge, "body_too_large")
				return
			}
			fail(c, http.StatusBadRequest, "invalid_order")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
		defer cancel()
		keys := c.Request.Header.Values("Idempotency-Key")
		var key string
		if len(keys) != 0 {
			if len(keys) != 1 || keys[0] == "" {
				fail(c, http.StatusBadRequest, "invalid_idempotency_key")
				return
			}
			key = keys[0]
		}
		reservation, replay, err := service.Reserve(ctx, req, key)
		if err != nil {
			handleError(c, err)
			return
		}
		if replay {
			c.JSON(http.StatusOK, reservation)
			return
		}
		c.JSON(http.StatusCreated, reservation)
	})
	orderByID := func(action func(context.Context, uint64) (order.Reservation, error)) gin.HandlerFunc {
		return func(c *gin.Context) {
			id, err := strconv.ParseUint(c.Param("id"), 10, 64)
			if err != nil || id == 0 {
				fail(c, http.StatusBadRequest, "invalid_order_id")
				return
			}
			ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
			defer cancel()
			res, err := action(ctx, id)
			if err != nil {
				handleError(c, err)
				return
			}
			c.JSON(http.StatusOK, res)
		}
	}
	router.GET("/orders/:id", orderByID(service.Get))
	router.POST("/orders/:id/confirm", orderByID(service.Confirm))
	router.GET("/inventory/:sku", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		stock, err := service.Inventory(ctx, c.Param("sku"))
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(http.StatusOK, stock)
	})
	return router
}

func handleError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, order.ErrInvalidOrder):
		fail(c, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, order.ErrOutOfStock):
		fail(c, http.StatusConflict, "stock_unavailable")
	case errors.Is(err, order.ErrIdempotencyConflict):
		fail(c, http.StatusConflict, "idempotency_conflict")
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

func fail(c *gin.Context, status int, code string) { c.JSON(status, gin.H{"error": code}) }
