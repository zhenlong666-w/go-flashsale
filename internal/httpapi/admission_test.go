package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestOrderAdmissionRejectsBeforeHandlerAndReusesSlot(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(gin.RecoveryWithWriter(io.Discard))
	admit := orderAdmission(1)
	running, release := make(chan struct{}), make(chan struct{})
	router.POST("/orders", admit, func(c *gin.Context) {
		close(running)
		<-release
		c.Status(http.StatusCreated)
	})
	router.POST("/campaigns/:id/orders", admit, func(c *gin.Context) {
		c.Status(http.StatusCreated)
	})
	router.POST("/panic", admit, func(c *gin.Context) { panic("test panic") })
	router.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusOK) })

	send := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- send(http.MethodPost, "/orders") }()
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	select {
	case <-running:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not reach handler")
	}
	got := send(http.MethodPost, "/campaigns/1/orders")
	if got.Code != 429 || got.Header().Get("Retry-After") != "1" || !strings.Contains(got.Body.String(), "order_busy") {
		t.Fatalf("full slots: status=%d retry=%q body=%s", got.Code, got.Header().Get("Retry-After"), got.Body.String())
	}
	if got := send(http.MethodGet, "/healthz"); got.Code != 200 {
		t.Fatalf("non-order route blocked: %d", got.Code)
	}
	unblock()
	select {
	case got := <-first:
		if got.Code != 201 {
			t.Fatalf("first request: %d", got.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not return")
	}
	if got := send(http.MethodPost, "/panic"); got.Code != 500 {
		t.Fatalf("panic recovery: %d", got.Code)
	}
	if got := send(http.MethodPost, "/campaigns/1/orders"); got.Code != 201 {
		t.Fatalf("slot not reused after panic: %d", got.Code)
	}
}
