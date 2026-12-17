package repository_test

import (
	"bytes"
	"context"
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

	"flashsale/internal/expiry"
	"flashsale/internal/httpapi"
	"flashsale/internal/order"
	"flashsale/internal/repository"
	"github.com/gin-gonic/gin"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMySQLReservation(t *testing.T) {
	db, client, urls := mysqlTestAPI(t, 0)
	first, second := urls[0], urls[1]
	verifyIdempotency(t, db, client, first, second)
	verifyCampaigns(t, db, client, first, second)

	t.Run("100 requests across two API instances compete for one unit", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1)
		start := make(chan struct{})
		results := make(chan response, 100)
		var group sync.WaitGroup
		servers := []string{first, second}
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
		if !t.Failed() {
			t.Logf("two HTTP instances, one unit: created=%d, stock_unavailable=%d; DB has one order and one reserved unit", created, conflicts)
		}
	})

	t.Run("second SKU shortage rolls back the first reservation", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 2, 0)
		result := reserve(client, first, buyer, []order.Item{{SKUID: skus[1], Quantity: 1}, {SKUID: skus[0], Quantity: 2}})
		if result.err != nil || result.status != http.StatusConflict || !strings.Contains(result.body, "stock_unavailable") {
			t.Fatalf("expected stock conflict, got %+v", result)
		}
		assertStock(t, db, skus[0], 2, 0)
		assertStock(t, db, skus[1], 0, 0)
		assertOrderCount(t, db, buyer, 0)
	})
	t.Run("concurrent confirmation and sweep move reserved stock only once", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1)
		res := createdOrder(t, reserve(client, first, buyer, []order.Item{{SKUID: skus[0], Quantity: 1}}))
		repo := repository.NewMySQL(db)
		ctx := t.Context()
		start := make(chan struct{})
		var group sync.WaitGroup
		for i := range 8 {
			group.Go(func() {
				<-start
				if i%2 == 0 {
					if changed, err := repo.Expire(ctx, res.ID); err != nil || changed {
						t.Errorf("early expiry = %v, %v", changed, err)
					}
					return
				}
				server := first
				if i%4 == 3 {
					server = second
				}
				got := confirm(client, server, res.ID)
				if got.err != nil || got.status != http.StatusOK || !strings.Contains(got.body, order.Confirmed) {
					t.Errorf("confirm: %+v", got)
				}
			})
		}
		close(start)
		group.Wait()
		assertStock(t, db, skus[0], 0, 0, 1)
	})

	t.Run("late confirmation is rejected and a fresh worker restores stock", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1, 2)
		res := createdOrder(t, reserve(client, first, buyer, []order.Item{{SKUID: skus[0], Quantity: 1}, {SKUID: skus[1], Quantity: 2}}))
		if err := db.Exec("UPDATE orders SET expires_at = UTC_TIMESTAMP(6) - INTERVAL 1 SECOND WHERE id = ?", res.ID).Error; err != nil {
			t.Fatal(err)
		}
		got := confirm(client, second, res.ID)
		if got.err != nil || got.status != http.StatusConflict || !strings.Contains(got.body, "order_expired") {
			t.Fatalf("late confirmation: %+v", got)
		}
		assertStock(t, db, skus[0], 0, 1)
		repo := repository.NewMySQL(db)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() { expiry.Run(ctx, repo, time.Hour) })
		}
		defer wg.Wait()
		defer cancel()
		for {
			current, err := repo.Get(ctx, res.ID, res.BuyerID)
			if err != nil {
				t.Fatal(err)
			}
			if current.Status == order.Expired {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		assertStock(t, db, skus[0], 1, 0)
		assertStock(t, db, skus[1], 2, 0)
		if changed, err := repo.Expire(ctx, res.ID); err != nil || changed {
			t.Errorf("repeat expiry = %v, %v", changed, err)
		}
	})

	t.Run("confirmation blocked on row lock cannot confirm after deadline", func(t *testing.T) {
		buyer, skus := fixtures(t, db, 1)
		res := createdOrder(t, reserve(client, first, buyer, []order.Item{{SKUID: skus[0], Quantity: 1}}))
		if err := db.Exec("UPDATE orders SET expires_at = UTC_TIMESTAMP(6) + INTERVAL 600000 MICROSECOND WHERE id = ?", res.ID).Error; err != nil {
			t.Fatal(err)
		}
		tx := db.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		var lockedID uint64
		if err := tx.Raw("SELECT id FROM orders WHERE id = ? FOR UPDATE", res.ID).Scan(&lockedID).Error; err != nil || lockedID != res.ID {
			t.Fatalf("lock order %d: got %d, %v", res.ID, lockedID, err)
		}
		result := make(chan response, 1)
		go func() { result <- confirm(client, second, res.ID) }()
		select {
		case got := <-result:
			t.Fatalf("confirmation did not wait for the lock: %+v", got)
		case <-time.After(700 * time.Millisecond):
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
		got := <-result
		if got.err != nil || got.status != http.StatusConflict || !strings.Contains(got.body, "order_expired") {
			t.Errorf("confirmation after lock wait: %+v", got)
		}
		assertStock(t, db, skus[0], 0, 1)
	})
}

func mysqlTestAPI(t *testing.T, maxInFlight int) (*gorm.DB, *http.Client, [2]string) {
	t.Helper()
	local := httpapi.Admission{MaxInFlight: maxInFlight}
	cfg := httpapi.Config{Admission: local}
	return mysqlTestAPIWithConfig(t, [2]httpapi.Config{cfg, cfg})
}

func mysqlTestAPIWithConfig(t *testing.T, configs [2]httpapi.Config) (*gorm.DB, *http.Client, [2]string) {
	t.Helper()
	dsn := os.Getenv("MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("set MYSQL_TEST_DSN to a local demo/test database initialized with db/init SQL migrations")
	}
	gin.SetMode(gin.TestMode)
	oldWriter := gin.DefaultWriter
	gin.DefaultWriter = io.Discard
	t.Cleanup(func() { gin.DefaultWriter = oldWriter })

	open := func(config httpapi.Config) (*gorm.DB, *httptest.Server) {
		t.Helper()
		db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(20)
		pool.SetMaxIdleConns(10)
		t.Cleanup(func() { _ = pool.Close() })
		server := httptest.NewServer(httpapi.New(order.NewService(repository.NewMySQL(db)), config))
		t.Cleanup(server.Close)
		return db, server
	}
	db, first := open(configs[0])
	_, second := open(configs[1])
	client := &http.Client{Timeout: 12 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	return db, client, [2]string{first.URL, second.URL}
}

func createdOrder(t *testing.T, result response) order.Reservation {
	t.Helper()
	var got order.Reservation
	if result.err != nil || result.status != http.StatusCreated {
		t.Fatalf("create order: %+v", result)
	}
	if err := json.Unmarshal([]byte(result.body), &got); err != nil || got.ID == 0 || got.BuyerID == 0 || got.Status != order.Pending || got.ExpiresAt.Sub(got.CreatedAt) != 15*time.Minute {
		t.Fatalf("invalid reservation: %+v, %v", got, err)
	}
	return got
}

func confirm(client *http.Client, url string, id uint64) response {
	res, err := client.Post(fmt.Sprintf("%s/orders/%d/confirm", url, id), "application/json", nil)
	if err != nil {
		return response{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return response{status: res.StatusCode, body: string(data), err: err}
}

type response struct {
	status     int
	retryAfter string
	body       string
	err        error
}

func reserve(client *http.Client, url string, buyer uint64, items []order.Item, key ...string) response {
	return postJSON(client, url+"/orders", order.Request{BuyerID: buyer, Items: items}, key...)
}

func postJSON(client *http.Client, url string, value any, key ...string) response {
	body, err := json.Marshal(value)
	if err != nil {
		return response{err: err}
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return response{err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if len(key) != 0 {
		req.Header.Set("Idempotency-Key", key[0])
	}
	res, err := client.Do(req)
	if err != nil {
		return response{err: err}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	return response{status: res.StatusCode, retryAfter: res.Header.Get("Retry-After"), body: string(data), err: err}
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
			if err := tx.Exec("DELETE FROM order_requests WHERE buyer_id = ?", buyer).Error; err != nil {
				return err
			}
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

func assertStock(t *testing.T, db *gorm.DB, sku string, available, reserved int64, sold ...int64) {
	t.Helper()
	var got order.Inventory
	if err := db.Table("inventory").Where("sku_id = ?", sku).Take(&got).Error; err != nil {
		t.Fatal(err)
	}
	wantSold := int64(0)
	if len(sold) > 0 {
		wantSold = sold[0]
	}
	if got.SKUID != sku || got.Available != available || got.Reserved != reserved || got.Sold != wantSold {
		t.Errorf("%s = %+v; want %d/%d/%d", sku, got, available, reserved, wantSold)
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
