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
	ID        uint64
	BuyerID   uint64
	Status    string
	CreatedAt time.Time
	ExpiresAt time.Time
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
				row, err := findOrder(tx, *existing)
				if err != nil {
					return err
				}
				// Matching normalized items are immutable; return current order status.
				result, replay = toReservation(row, req.Items), true
				return nil
			}
		}
		for _, item := range req.Items {
			result := tx.Exec(`UPDATE inventory SET available = available - ?, reserved = reserved + ?
				WHERE sku_id = ? AND available >= ?`, item.Quantity, item.Quantity, item.SKUID, item.Quantity)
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
		row.CreatedAt, row.ExpiresAt = clock.CreatedAt, clock.ExpiresAt
		if err := tx.Table("orders").Create(&row).Error; err != nil {
			return fmt.Errorf("insert order: %w", err)
		}
		items := make([]orderItemRow, 0, len(req.Items))
		for _, item := range req.Items {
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
		result = toReservation(row, req.Items)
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
