package expiry

import (
	"context"
	"log/slog"
	"time"
)

type Store interface {
	ExpiredIDs(context.Context, int) ([]uint64, error)
	Expire(context.Context, uint64) (bool, error)
}

// Run sweeps immediately on startup, then periodically. The channel is only
// a wake-up signal; pending work is always stored in MySQL, never in memory.
func Run(ctx context.Context, store Store, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sweep, cancel := context.WithTimeout(ctx, 5*time.Second)
		scan(sweep, store)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func scan(ctx context.Context, store Store) {
	ids, err := store.ExpiredIDs(ctx, 64)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("scan expired orders", "error", err)
		}
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		changed, err := store.Expire(attempt, id)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("release expired order", "order_id", id, "error", err)
		}
		if changed {
			slog.Info("released expired order", "order_id", id)
		}
	}
}
