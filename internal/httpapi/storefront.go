package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"flashsale/internal/order"
	"github.com/gin-gonic/gin"
)

func registerStorefrontAPI(router *gin.RouterGroup, service *order.Service, protectedRead gin.HandlerFunc) {
	router.GET("/products", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		products, err := service.Products(ctx)
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(http.StatusOK, products)
	})
	router.GET("/orders", protectedRead, func(c *gin.Context) {
		buyerID := c.GetUint64(visitorBuyerKey)
		if buyerID == 0 { // Only local mode allows caller-selected buyers.
			var err error
			buyerID, err = strconv.ParseUint(c.Query("buyer_id"), 10, 64)
			if err != nil || buyerID == 0 {
				fail(c, http.StatusBadRequest, "invalid_buyer_id")
				return
			}
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
		defer cancel()
		orders, err := service.RecentOrders(ctx, buyerID)
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(http.StatusOK, orders)
	})
}
