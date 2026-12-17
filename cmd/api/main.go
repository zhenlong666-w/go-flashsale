package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"flashsale/internal/accounts"
	"flashsale/internal/expiry"
	"flashsale/internal/fulfillment"
	"flashsale/internal/httpapi"
	"flashsale/internal/order"
	"flashsale/internal/ratelimit"
	"flashsale/internal/repository"
	"flashsale/internal/rounds"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

func main() {
	if err := run(); err != nil {
		slog.Error("api exited", "error", err)
		os.Exit(1)
	}
}

func run() error {
	maxInFlight := 16
	if value := os.Getenv("ORDER_MAX_IN_FLIGHT"); value != "" {
		n, err := strconv.ParseUint(value, 10, 16)
		if err != nil || n > 1024 {
			return fmt.Errorf("ORDER_MAX_IN_FLIGHT must be an integer from 0 to 1024")
		}
		maxInFlight = int(n)
	}
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	dsn := os.Getenv("MYSQL_DSN")
	origin := os.Getenv("STOREFRONT_PUBLIC_ORIGIN")
	var visitors *httpapi.VisitorSessions
	if origin != "" {
		var err error
		visitors, err = httpapi.NewVisitorSessions(origin, os.Getenv("FLASHSALE_SESSION_KEY"))
		if err != nil {
			return err
		}
		if dsn == "" {
			return errors.New("visitor mode requires MYSQL_DSN for an isolated demo database")
		}
	}
	autoRounds := os.Getenv("STOREFRONT_AUTO_ROUNDS")
	if autoRounds != "" && autoRounds != "0" && autoRounds != "1" {
		return errors.New("STOREFRONT_AUTO_ROUNDS must be 0 or 1")
	}
	if autoRounds == "1" && visitors == nil {
		return errors.New("STOREFRONT_AUTO_ROUNDS requires visitor mode and an isolated database")
	}
	accountMode := os.Getenv("STOREFRONT_ACCOUNTS")
	if accountMode != "" && accountMode != "0" && accountMode != "1" {
		return errors.New("STOREFRONT_ACCOUNTS must be 0 or 1")
	}
	if accountMode == "1" && visitors == nil {
		return errors.New("STOREFRONT_ACCOUNTS requires visitor mode and an isolated database")
	}
	if !strings.HasPrefix(origin, "https://") {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("without a public HTTPS origin, HTTP_ADDR must use an explicit loopback IP")
		}
	}
	if dsn == "" {
		dsn = "flashsale:flashsale_dev@tcp(127.0.0.1:13307)/flashsale?parseTime=true&timeout=3s"
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		return fmt.Errorf("open MySQL: %w", err)
	}
	pool, err := db.DB()
	if err != nil {
		return err
	}
	defer pool.Close()
	pool.SetMaxOpenConns(20)
	pool.SetMaxIdleConns(10)
	pool.SetConnMaxLifetime(3 * time.Minute)

	rate := 32
	if value := os.Getenv("ORDER_RATE_LIMIT"); value != "" {
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil || n > 100000 {
			return fmt.Errorf("ORDER_RATE_LIMIT must be an integer from 0 to 100000")
		}
		rate = int(n)
	}
	if visitors != nil && (rate == 0 || maxInFlight == 0) {
		return errors.New("visitor mode requires positive ORDER_MAX_IN_FLIGHT and ORDER_RATE_LIMIT")
	}
	repo := repository.NewMySQL(db)
	ctxSchema, cancelSchema := context.WithTimeout(context.Background(), 3*time.Second)
	schemaErr := repo.CheckMerchantSchema(ctxSchema)
	cancelSchema()
	if schemaErr != nil {
		return fmt.Errorf("merchant schema not ready: apply missing 006_accounts.sql, 008_merchant_storefront.sql, 012_merchant_restock.sql and 013_product_listing.sql in order: %w", schemaErr)
	}
	var accountStore *accounts.MySQL
	if accountMode == "1" {
		accountStore = accounts.NewMySQL(pool)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := accountStore.CheckSchema(ctx)
		cancel()
		if err != nil {
			return errors.New("account schema not ready: apply 006_accounts.sql to the isolated demo database")
		}
	}
	if visitors != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		err := repo.CheckCheckoutSchema(ctx)
		cancel()
		if err != nil {
			return fmt.Errorf("checkout schema not ready: apply missing migrations in order: 009_checkout.sql, 010_checkout_fulfillment.sql, 011_checkout_cancellation.sql: %w", err)
		}
	}
	var trustedProxy []string
	if value := os.Getenv("FLASHSALE_TRUSTED_PROXY_IP"); value != "" {
		ip, err := netip.ParseAddr(value)
		if visitors == nil || err != nil || ip.IsUnspecified() || ip.Zone() != "" {
			return errors.New("FLASHSALE_TRUSTED_PROXY_IP must be one exact proxy IP in visitor mode")
		}
		trustedProxy = []string{ip.Unmap().String()}
	}
	config := httpapi.Config{
		Visitors:  visitors,
		Admission: httpapi.Admission{MaxInFlight: maxInFlight},
		Ready:     pool.PingContext,
	}
	if rate > 0 {
		redisURL := os.Getenv("REDIS_URL")
		if redisURL == "" {
			redisURL = "redis://127.0.0.1:16379/0"
		}
		opts, err := redis.ParseURL(redisURL)
		if err != nil {
			return errors.New("invalid REDIS_URL; expected a Redis connection URL")
		}
		opts.DialTimeout = 100 * time.Millisecond
		opts.ReadTimeout = 100 * time.Millisecond
		opts.WriteTimeout = 100 * time.Millisecond
		opts.PoolTimeout = 100 * time.Millisecond
		opts.ContextTimeoutEnabled = true
		opts.DialerRetries = 1
		opts.MaxRetries = -1
		client := redis.NewClient(opts)
		defer client.Close()
		config.Admission.RateLimiter = ratelimit.NewRedis(client, "flashsale:order-rate:v1", rate, time.Second)
		if visitors != nil {
			if accountStore != nil {
				config.Merchant = order.NewMerchantService(repo)
				config.Accounts = httpapi.AccountConfig{
					Service: accounts.New(accountStore),
					Address: ratelimit.NewKeyedRedis(client, "flashsale:auth:address:v1:", 16, time.Minute),
					Login:   ratelimit.NewKeyedRedis(client, "flashsale:auth:login:v1:", 12, time.Minute),
				}
			}
			config.Checkout = order.NewCheckoutService(repo)
			config.VisitorLimits.Address = ratelimit.NewKeyedRedis(client, "flashsale:public:address:v1:", 120, 10*time.Second)
			config.VisitorLimits.Write = ratelimit.NewKeyedRedis(client, "flashsale:public:write:v1:", 6, 10*time.Second)
			config.Ready = func(ctx context.Context) error {
				if err := pool.PingContext(ctx); err != nil {
					return err
				}
				return client.Ping(ctx).Err()
			}
		}
	}

	router := httpapi.New(order.NewService(repo), config)
	if err := router.SetTrustedProxies(trustedProxy); err != nil {
		return errors.New("invalid trusted proxy IP")
	}
	srv := &http.Server{
		Addr: addr, Handler: router,
		ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	workerCtx, cancelWorker := context.WithCancel(ctx)
	var workers sync.WaitGroup
	workers.Go(func() { expiry.Run(workerCtx, repo, time.Second) })
	if config.Checkout != nil {
		workers.Go(func() { fulfillment.Run(workerCtx, repo) })
	}
	if accountStore != nil {
		workers.Go(func() { accountStore.Prune(workerCtx) })
	}
	if autoRounds == "1" {
		workers.Go(func() { rounds.Run(workerCtx, repo) })
	}
	defer func() {
		cancelWorker()
		workers.Wait()
	}()
	done := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", addr, "max_order_in_flight", maxInFlight, "shared_order_limit_per_second", rate, "visitor_mode", visitors != nil)
		done <- srv.ListenAndServe()
	}()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		stop()
		shutdown, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}
