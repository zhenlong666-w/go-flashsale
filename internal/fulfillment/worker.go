package fulfillment

import (
	"context"
	"log/slog"
	"time"
)

type Store interface {
	ShipDueCheckouts(context.Context, int) (int64, error)
}

// Run ships immediately on startup and then at most one batch per tick.
func Run(ctx context.Context, store Store) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		shipped, err := store.ShipDueCheckouts(attempt, 50)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("ship checkout batch", "error", err)
		}
		if err == nil && shipped > 0 {
			slog.Info("shipped demo checkout orders", "count", shipped)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
