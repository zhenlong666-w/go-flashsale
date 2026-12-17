package repository

import (
	"context"
	"errors"
	"fmt"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func toReservation(row orderRow, items []order.Item) order.Reservation {
	return order.Reservation{
		ID: row.ID, BuyerID: row.BuyerID, CampaignID: row.CampaignID, Status: row.Status,
		CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt, Items: items,
	}
}

func findOrder(db *gorm.DB, id, buyerID uint64) (orderRow, error) {
	var row orderRow
	query := db.Table("orders").Where("id = ?", id)
	if buyerID != 0 {
		query = query.Where("buyer_id = ?", buyerID)
	}
	err := query.Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, order.ErrOrderNotFound
	}
	return row, err
}

func orderItems(db *gorm.DB, id uint64) ([]order.Item, error) {
	var rows []orderItemRow
	if err := db.Table("order_items").Where("order_id = ?", id).Order("sku_id").Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("order %d has no items", id)
	}
	items := make([]order.Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, order.Item{SKUID: row.SKUID, Quantity: row.Quantity})
	}
	return items, nil
}

func (r *MySQL) Get(ctx context.Context, id, buyerID uint64) (order.Reservation, error) {
	db := r.db.WithContext(ctx)
	row, err := findOrder(db, id, buyerID)
	if err != nil {
		return order.Reservation{}, err
	}
	items, err := orderItems(db, id)
	return toReservation(row, items), err
}

func (r *MySQL) Confirm(ctx context.Context, id, buyerID uint64) (order.Reservation, error) {
	res, _, err := r.transition(ctx, id, buyerID, true)
	return res, err
}

func (r *MySQL) Expire(ctx context.Context, id uint64) (bool, error) {
	_, changed, err := r.transition(ctx, id, 0, false)
	if errors.Is(err, order.ErrOrderNotFound) {
		return false, nil
	}
	return changed, err
}

func (r *MySQL) ExpiredIDs(ctx context.Context, limit int) ([]uint64, error) {
	var ids []uint64
	err := r.db.WithContext(ctx).Table("orders").Where("status = ? AND expires_at <= UTC_TIMESTAMP(6)", order.Pending).
		Order("expires_at, id").Limit(limit).Pluck("id", &ids).Error
	return ids, err
}

func (r *MySQL) transition(ctx context.Context, id, buyerID uint64, confirm bool) (order.Reservation, bool, error) {
	var reservation order.Reservation
	var changed bool
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		row, err := findOrder(tx.Clauses(clause.Locking{Strength: "UPDATE"}), id, buyerID)
		if err != nil {
			return err
		}
		if confirm && row.Status == order.Expired {
			return order.ErrOrderExpired
		}
		if !confirm && row.Status != order.Pending {
			return nil
		}
		if row.Status == order.Pending {
			where, to := "expires_at <= UTC_TIMESTAMP(6)", order.Expired
			stockSQL := "UPDATE inventory SET reserved = reserved - ?, available = available + ? WHERE sku_id = ? AND reserved >= ?"
			if confirm {
				where, to = "expires_at > UTC_TIMESTAMP(6)", order.Confirmed
				stockSQL = "UPDATE inventory SET reserved = reserved - ?, sold = sold + ? WHERE sku_id = ? AND reserved >= ?"
			}
			// This is a new statement after acquiring the row lock. MySQL's
			// UTC_TIMESTAMP is fixed at statement start, not at lock acquisition.
			result := tx.Table("orders").Where("id = ? AND status = ?", id, order.Pending).Where(where).Update("status", to)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				if confirm {
					return order.ErrOrderExpired
				}
				return nil
			}
			items, err := orderItems(tx, id)
			if err != nil {
				return err
			}
			if to == order.Expired && row.CampaignID != nil {
				if err := releaseCampaignClaim(tx, row); err != nil {
					return err
				}
			}
			for _, item := range items {
				result := tx.Exec(stockSQL, item.Quantity, item.Quantity, item.SKUID, item.Quantity)
				if result.Error != nil {
					return fmt.Errorf("move stock for %s: %w", item.SKUID, result.Error)
				}
				if result.RowsAffected != 1 {
					return fmt.Errorf("missing reserved stock for order %d, SKU %s", id, item.SKUID)
				}
			}
			row.Status = to
			reservation, changed = toReservation(row, items), true
			return nil
		}
		// A repeated confirmation of an already confirmed order is a readback.
		items, err := orderItems(tx, id)
		reservation = toReservation(row, items)
		return err
	})
	if err != nil {
		return order.Reservation{}, false, err
	}
	return reservation, changed, nil
}
