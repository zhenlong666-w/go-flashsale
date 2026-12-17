package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"flashsale/internal/order"
	"gorm.io/gorm"
)

type MySQL struct{ db *gorm.DB }

func NewMySQL(db *gorm.DB) *MySQL { return &MySQL{db: db} }

type orderRow struct {
	ID         uint64
	BuyerID    uint64
	CampaignID *uint64
	Status     string
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

type orderItemRow struct {
	OrderID  uint64
	SKUID    string `gorm:"column:sku_id"`
	Quantity int64
}

func (r *MySQL) Reserve(ctx context.Context, req order.Request, idem order.Idempotency) (order.Reservation, bool, error) {
	row := orderRow{BuyerID: req.BuyerID, Status: order.Pending}
	var result order.Reservation
	var replay bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if idem.Key != "" {
			existing, err := lockRequest(tx, req.BuyerID, idem)
			if err != nil {
				return err
			}
			if existing != nil {
				row, err := findOrder(tx, *existing, req.BuyerID)
				if err != nil {
					return err
				}
				items, err := orderItems(tx, row.ID)
				if err != nil {
					return err
				}
				result, replay = toReservation(row, items), true
				return nil
			}
		}
		itemsToReserve := req.Items
		var campaign order.Campaign
		if req.CampaignID != 0 {
			var err error
			campaign, err = claimCampaign(tx, req.CampaignID, req.BuyerID)
			if err != nil {
				return err
			}
			row.CampaignID = &campaign.ID
			itemsToReserve = []order.Item{{SKUID: campaign.SKUID, Quantity: 1}}
		}
		for _, item := range itemsToReserve {
			result := tx.Exec(`UPDATE inventory SET available = available - ?, reserved = reserved + ?
				WHERE sku_id = ? AND available >= ? AND campaign_only = ?`, item.Quantity, item.Quantity, item.SKUID, item.Quantity, req.CampaignID != 0)
			if result.Error != nil {
				return fmt.Errorf("reserve %s: %w", item.SKUID, result.Error)
			}
			if result.RowsAffected != 1 {
				return fmt.Errorf("%w: %s", order.ErrOutOfStock, item.SKUID)
			}
		}
		// Use the database clock after inventory locks are acquired, so waiting
		// for upstream orders does not consume the checkout window.
		var clock struct{ CreatedAt, ExpiresAt time.Time }
		if err := tx.Raw("SELECT UTC_TIMESTAMP(6) AS created_at, UTC_TIMESTAMP(6) + INTERVAL 15 MINUTE AS expires_at").Scan(&clock).Error; err != nil {
			return fmt.Errorf("read order timestamps: %w", err)
		}
		if row.CampaignID != nil && (clock.CreatedAt.Before(campaign.StartsAt) || !clock.CreatedAt.Before(campaign.EndsAt)) {
			return order.ErrCampaignInactive
		}
		row.CreatedAt, row.ExpiresAt = clock.CreatedAt, clock.ExpiresAt
		if err := tx.Table("orders").Create(&row).Error; err != nil {
			return fmt.Errorf("insert order: %w", err)
		}
		items := make([]orderItemRow, 0, len(itemsToReserve))
		for _, item := range itemsToReserve {
			items = append(items, orderItemRow{OrderID: row.ID, SKUID: item.SKUID, Quantity: item.Quantity})
		}
		if err := tx.Table("order_items").Create(&items).Error; err != nil {
			return fmt.Errorf("insert order items: %w", err)
		}
		if idem.Key != "" {
			update := tx.Exec("UPDATE order_requests SET order_id = ? WHERE buyer_id = ? AND request_key = ? AND order_id IS NULL", row.ID, req.BuyerID, idem.Key)
			if update.Error != nil {
				return update.Error
			}
			if update.RowsAffected != 1 {
				return fmt.Errorf("could not link request to order %d", row.ID)
			}
		}
		if row.CampaignID != nil {
			if err := finishCampaignClaim(tx, row); err != nil {
				return err
			}
		}
		result = toReservation(row, itemsToReserve)
		return nil
	})
	if err != nil {
		return order.Reservation{}, false, err
	}
	return result, replay, nil
}

func (r *MySQL) Inventory(ctx context.Context, sku string) (order.Inventory, error) {
	var stock order.Inventory
	err := r.db.WithContext(ctx).Table("inventory").Where("sku_id = ?", sku).Take(&stock).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return stock, order.ErrNotFound
	}
	return stock, err
}
