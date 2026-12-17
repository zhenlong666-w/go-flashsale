package repository

import (
	"context"
	"errors"
	"time"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// OpenDemoRound replenishes demo stock and opens one future campaign atomically.
// A zero campaign means the existing round or its unpaid orders still own the SKU.
func (r *MySQL) OpenDemoRound(ctx context.Context, sku string, minimum int64, notice, duration time.Duration) (order.Campaign, error) {
	if minimum <= 0 || notice < 0 || duration < time.Microsecond {
		return order.Campaign{}, errors.New("invalid demo round parameters")
	}
	var opened order.Campaign
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stock order.Inventory
		if err := tx.Table("inventory").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", sku).Take(&stock).Error; err != nil {
			return err
		}
		if !stock.CampaignOnly {
			return order.ErrCampaignSKU
		}
		if stock.Reserved != 0 {
			return nil
		}
		// Read time and check existing campaigns only after taking the inventory
		// lock. This is the first consistent read in the transaction so it sees
		// a preceding scheduler's committed campaign after waiting for that lock.
		var state struct {
			CheckedAt time.Time
			Busy      bool
		}
		if err := tx.Raw(`SELECT UTC_TIMESTAMP(6) AS checked_at,
			EXISTS (SELECT 1 FROM campaigns WHERE sku_id = ? AND ends_at > UTC_TIMESTAMP(6)) AS busy`, sku).Scan(&state).Error; err != nil {
			return err
		}
		if state.Busy {
			return nil
		}
		if stock.Available < minimum {
			if err := tx.Exec("UPDATE inventory SET available = ? WHERE sku_id = ?", minimum, sku).Error; err != nil {
				return err
			}
		}
		start := state.CheckedAt.Add(notice).Truncate(time.Microsecond)
		opened = order.Campaign{SKUID: sku, StartsAt: start, EndsAt: start.Add(duration).Truncate(time.Microsecond)}
		return tx.Table("campaigns").Create(&opened).Error
	})
	if err != nil {
		return order.Campaign{}, err
	}
	return opened, nil
}
