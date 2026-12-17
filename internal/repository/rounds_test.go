package repository_test

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"flashsale/internal/order"
	"flashsale/internal/repository"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMySQLDemoRounds(t *testing.T) {
	dsn := os.Getenv("MYSQL_TEST_DSN")
	if dsn == "" {
		t.Skip("set MYSQL_TEST_DSN to a demo/test database")
	}
	open := func() *gorm.DB {
		t.Helper()
		db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			t.Fatal(err)
		}
		pool, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = pool.Close() })
		return db
	}
	db, other := open(), open()
	repo := repository.NewMySQL(db)
	second := repository.NewMySQL(other)
	service := order.NewService(repo)
	ctx := t.Context()
	buyer, skus := fixtures(t, db, 0, 0)
	sku, rollbackSKU := skus[0], skus[1]
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	mustExec("UPDATE inventory SET campaign_only = TRUE WHERE sku_id IN ?", skus)
	t.Cleanup(func() {
		for _, stmt := range []string{
			"DELETE FROM campaign_claims WHERE buyer_id = ?",
			"DELETE FROM order_requests WHERE buyer_id = ?",
			"DELETE i FROM order_items i JOIN orders o ON i.order_id = o.id WHERE o.buyer_id = ?",
			"DELETE FROM orders WHERE buyer_id = ?",
		} {
			if err := db.Exec(stmt, buyer).Error; err != nil {
				t.Error(err)
			}
		}
		if err := db.Exec("DELETE FROM campaigns WHERE sku_id IN ?", skus).Error; err != nil {
			t.Error(err)
		}
	})
	launch := func(where string, floor int64, notice time.Duration) order.Campaign {
		t.Helper()
		c, err := repo.OpenDemoRound(ctx, where, floor, notice, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	stall := func(floor int64) {
		t.Helper()
		if got := launch(sku, floor, 0); got.ID != 0 {
			t.Fatalf("opened while SKU busy: %+v", got)
		}
	}
	end := func(id uint64) {
		t.Helper()
		mustExec("UPDATE campaigns SET starts_at = UTC_TIMESTAMP(6) - INTERVAL 2 SECOND, ends_at = UTC_TIMESTAMP(6) - INTERVAL 1 SECOND WHERE id = ?", id)
	}
	start := make(chan struct{})
	opened := make(chan order.Campaign, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		worker := []*repository.MySQL{repo, second}[i%2]
		wg.Go(func() {
			<-start
			got, err := worker.OpenDemoRound(ctx, sku, 1, time.Minute, time.Hour)
			if err != nil {
				t.Error(err)
			}
			if got.ID != 0 {
				opened <- got
			}
		})
	}
	close(start)
	wg.Wait()
	close(opened)
	if len(opened) != 1 {
		t.Fatalf("opened %d rounds, want one", len(opened))
	}
	first := <-opened
	if first.EndsAt.Sub(first.StartsAt) != time.Hour {
		t.Fatalf("wrong window: %+v", first)
	}
	stall(4) // Existing preview blocks a second top-up.
	assertStock(t, db, sku, 1, 0)
	if _, _, err := service.ReserveCampaign(ctx, first.ID, buyer, "first"); !errors.Is(err, order.ErrCampaignInactive) {
		t.Fatalf("reserve during preview: %v", err)
	}
	mustExec("UPDATE campaigns SET starts_at = UTC_TIMESTAMP(6) - INTERVAL 1 SECOND WHERE id = ?", first.ID)
	paid, _, err := service.ReserveCampaign(ctx, first.ID, buyer, "first")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Confirm(ctx, paid.ID, buyer); err != nil {
		t.Fatal(err)
	}
	stall(4) // Sold out while still active: wait until the next round.
	assertStock(t, db, sku, 0, 0, 1)
	end(first.ID)
	next := launch(sku, 1, 0)
	if next.ID == 0 {
		t.Fatal("sold out SKU did not reopen")
	}
	if replay, reused, err := service.ReserveCampaign(ctx, first.ID, buyer, "first"); err != nil || !reused || replay.ID != paid.ID {
		t.Fatalf("old round replay: %+v, %v, %v", replay, reused, err)
	}
	pending, _, err := service.ReserveCampaign(ctx, next.ID, buyer, "second")
	if err != nil {
		t.Fatal(err)
	}
	end(next.ID)
	stall(4)
	assertStock(t, db, sku, 0, 1, 1)
	mustExec("UPDATE orders SET expires_at = UTC_TIMESTAMP(6) - INTERVAL 1 SECOND WHERE id = ?", pending.ID)
	if changed, err := repo.Expire(ctx, pending.ID); err != nil || !changed {
		t.Fatalf("expire pending order: %v, %v", changed, err)
	}
	if resumed := launch(sku, 4, 0); resumed.ID == 0 {
		t.Fatal("SKU did not reopen after expiration")
	}
	assertStock(t, db, sku, 4, 0, 1)

	failure := errors.New("inject campaign insert failure")
	if err := other.Callback().Create().Before("gorm:create").Register("test:reject_campaign", func(tx *gorm.DB) {
		if tx.Statement.Table == "campaigns" {
			tx.AddError(failure)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := second.OpenDemoRound(ctx, rollbackSKU, 3, 0, time.Hour); got.ID != 0 || !errors.Is(err, failure) {
		t.Fatalf("failed campaign creation = %+v, %v", got, err)
	}
	assertStock(t, db, rollbackSKU, 0, 0)
	mustExec("UPDATE inventory SET available = 5 WHERE sku_id = ?", rollbackSKU)
	if got := launch(rollbackSKU, 3, 0); got.ID == 0 {
		t.Fatal("did not reopen after failed transaction")
	}
	assertStock(t, db, rollbackSKU, 5, 0)
}
