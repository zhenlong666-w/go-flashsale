package rounds

import (
	"context"
	"log/slog"
	"time"

	"flashsale/internal/order"
)

type Store interface {
	OpenDemoRound(context.Context, string, int64, time.Duration, time.Duration) (order.Campaign, error)
}

// Run checks immediately on boot. Nothing needs to be replayed from memory
// after a restart; committed campaigns and inventory live in MySQL.
func Run(ctx context.Context, store Store) {
	items := []struct {
		sku string
		min int64
	}{{"FLASH-KEYBOARD", 10}, {"FLASH-MOUSE", 16}, {"FLASH-HEADSET", 8}}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		for _, item := range items {
			if ctx.Err() != nil {
				return
			}
			attempt, cancel := context.WithTimeout(ctx, time.Second)
			campaign, err := store.OpenDemoRound(attempt, item.sku, item.min, 20*time.Second, 3*time.Minute)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("schedule demo round", "sku", item.sku, "error", err)
			}
			if campaign.ID != 0 && err == nil {
				slog.Info("scheduled demo round", "sku", item.sku, "campaign_id", campaign.ID, "starts_at", campaign.StartsAt, "ends_at", campaign.EndsAt)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
