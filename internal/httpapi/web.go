package httpapi

import (
	"embed"
	"net/http"

	"github.com/gin-gonic/gin"
)

//go:embed web/*
var storefrontFiles embed.FS

func registerStorefrontPages(router *gin.Engine) {
	assets := []struct{ route, name, mediaType string }{
		{"/", "index.html", "text/html; charset=utf-8"},
		{"/assets/store.css", "store.css", "text/css; charset=utf-8"},
		{"/assets/store.js", "store.js", "text/javascript; charset=utf-8"},
		{"/assets/cart.mjs", "cart.mjs", "text/javascript; charset=utf-8"},
		{"/assets/sellers.mjs", "sellers.mjs", "text/javascript; charset=utf-8"},
	}
	for _, asset := range assets {
		content, err := storefrontFiles.ReadFile("web/" + asset.name)
		if err != nil {
			panic(err)
		}
		serve := func(c *gin.Context) {
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Content-Type-Options", "nosniff")
			c.Data(http.StatusOK, asset.mediaType, content)
		}
		router.GET(asset.route, serve)
		router.HEAD(asset.route, serve)
	}
}
