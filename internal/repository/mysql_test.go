package repository_test

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"flashsale/internal/httpapi"
	"flashsale/internal/order"
	"flashsale/internal/repository"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMySQLReservation(t *testing.T) {
	dsn := os.Getenv("MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("set MYSQL_TEST_DSN to a local demo/test database initialized with db/init/001_schema.sql")
	}
	gin.SetMode(gin.TestMode)
	oldWriter := gin.DefaultWriter
	gin.DefaultWriter = io.Discard
	t.Cleanup(func() { gin.DefaultWriter = oldWriter })

	open := func() (*gorm.DB, *httptest.Server) {
		t.Helper()
		db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(16)
		t.Cleanup(func() { _ = pool.Close() })
		server := httptest.NewServer(httpapi.New(order.NewService(repository.NewMySQL(db))))
		t.Cleanup(server.Close)
		return db, server
	}
	db, first := open()
	_, second := open()
	client := &http.Client{Timeout: 12 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	t.Run("100 requests across two API instances compete for one unit", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1)
		start := make(chan struct{})
		results := make(chan response, 100)
		var group sync.WaitGroup
		servers := []string{first.URL, second.URL}
		for i := range 100 {
			group.Go(func() {
				<-start
				results <- reserve(client, servers[i%len(servers)], buyer, []order.Item{{SKUID: skus[0], Quantity: 1}})
			})
		}
		close(start)
		group.Wait()
		close(results)
		created, conflicts := 0, 0
		for result := range results {
			switch {
			case result.err == nil && result.status == http.StatusCreated:
				created++
				var got order.Reservation
				if err := json.Unmarshal([]byte(result.body), &got); err != nil || got.ID == 0 || got.Status != "PENDING" {
					t.Errorf("invalid successful response: %s (%v)", result.body, err)
				}
			case result.err == nil && result.status == http.StatusConflict && strings.Contains(result.body, "stock_unavailable"):
				conflicts++
			default:
				t.Errorf("unexpected response: %+v", result)
			}
		}
		if created != 1 || conflicts != 99 {
			t.Errorf("created=%d conflicts=%d, want 1/99", created, conflicts)
		}
		assertStock(t, db, skus[0], 0, 1)
		assertOrderCount(t, db, buyer, 1)
	})

	t.Run("second SKU shortage rolls back the first reservation", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 2, 0)
		result := reserve(client, first.URL, buyer, []order.Item{{SKUID: skus[1], Quantity: 1}, {SKUID: skus[0], Quantity: 2}})
		if result.err != nil || result.status != http.StatusConflict || !strings.Contains(result.body, "stock_unavailable") {
			t.Fatalf("expected stock conflict, got %+v", result)
		}
		assertStock(t, db, skus[0], 2, 0)
		assertStock(t, db, skus[1], 0, 0)
		assertOrderCount(t, db, buyer, 0)
	})
}

type response struct {
	status int
	body   string
	err    error
}

func reserve(client *http.Client, url string, buyer uint64, items []order.Item) response {
	body, err := json.Marshal(order.Request{BuyerID: buyer, Items: items})
	if err != nil {
		return response{err: err}
	}
	res, err := client.Post(url+"/orders", "application/json", bytes.NewReader(body))
	if err != nil {
		return response{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return response{status: res.StatusCode, body: string(data), err: err}
}

func fixtures(t *testing.T, db *gorm.DB, quantities ...int) (uint64, []string) {
	t.Helper()
	var tag [8]byte
	if _, err := rand.Read(tag[:]); err != nil {
		t.Fatal(err)
	}
	buyer := binary.BigEndian.Uint64(tag[:])>>1 | 1<<62
	skus := make([]string, 0, len(quantities))
	t.Cleanup(func() {
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("DELETE i FROM order_items i JOIN orders o ON i.order_id = o.id WHERE o.buyer_id = ?", buyer).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM orders WHERE buyer_id = ?", buyer).Error; err != nil {
				return err
			}
			return tx.Exec("DELETE FROM inventory WHERE sku_id IN ?", skus).Error
		})
		if err != nil {
			t.Errorf("clean test fixtures: %v", err)
		}
	})
	for i, quantity := range quantities {
		sku := fmt.Sprintf("T-%X-%02d", tag, i)
		if err := db.Exec("INSERT INTO inventory (sku_id, available) VALUES (?, ?)", sku, quantity).Error; err != nil {
			t.Fatal(err)
		}
		skus = append(skus, sku)
	}
	return buyer, skus
}

func assertStock(t *testing.T, db *gorm.DB, sku string, available, reserved int64) {
	t.Helper()
	var got order.Inventory
	if err := db.Table("inventory").Where("sku_id = ?", sku).Take(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.SKUID != sku || got.Available != available || got.Reserved != reserved || got.Sold != 0 {
		t.Errorf("%s = %+v; want %d/%d/0", sku, got, available, reserved)
	}
}

func assertOrderCount(t *testing.T, db *gorm.DB, buyer uint64, want int64) {
	t.Helper()
	var got int64
	if err := db.Table("orders").Where("buyer_id = ?", buyer).Count(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("order count = %d, want %d", got, want)
	}
}
