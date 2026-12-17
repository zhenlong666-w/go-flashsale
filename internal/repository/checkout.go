package repository

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const checkoutColumns = "id, total_cents, created_at, status, shipped_at, received_at, cancelled_at"

type checkoutItemRow struct {
	OrderID            uint64
	order.CheckoutItem `gorm:"embedded"`
}

// CheckCheckoutSchema validates the columns used by checkout and fulfillment
// without reading order data or modifying the database.
func (r *MySQL) CheckCheckoutSchema(ctx context.Context) error {
	return r.db.WithContext(ctx).Exec(`SELECT o.id, o.buyer_id, o.request_key, o.request_hash,
        o.total_cents, o.created_at, o.status, o.shipped_at, o.received_at, o.cancelled_at,
        i.order_id, i.sku_id, i.name, i.quantity, i.unit_price_cents
        FROM checkout_orders o JOIN checkout_items i ON i.order_id = o.id LIMIT 0`).Error
}

func (r *MySQL) Checkout(ctx context.Context, buyer uint64, lines []order.CartLine, idem order.Idempotency) (result order.CheckoutOrder, replay bool, err error) {
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Claim the buyer/key first; a failed checkout rolls this row back as well.
		if err := tx.Exec(`INSERT INTO checkout_orders (buyer_id, request_key, request_hash) VALUES (?, ?, ?)
            ON DUPLICATE KEY UPDATE id = id`, buyer, idem.Key, idem.Digest[:]).Error; err != nil {
			return err
		}
		var row struct {
			order.CheckoutOrder `gorm:"embedded"`
			RequestHash         []byte
		}
		if err := tx.Table("checkout_orders").Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("buyer_id = ? AND request_key = ?", buyer, idem.Key).Take(&row).Error; err != nil {
			return err
		}
		if !bytes.Equal(row.RequestHash, idem.Digest[:]) {
			return order.ErrIdempotencyConflict
		}
		result = row.CheckoutOrder
		// Zero is visible only inside the transaction that inserted the placeholder.
		if result.TotalCents != 0 {
			replay = true
			orders := []order.CheckoutOrder{result}
			if err := checkoutItems(tx, orders); err != nil {
				return err
			}
			result = orders[0]
			return nil
		}
		items := make([]checkoutItemRow, 0, len(lines))
		for _, line := range lines { // sorted by SKU before acquiring any inventory lock
			var stock order.Inventory
			err := tx.Table("inventory").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", line.SKUID).Take(&stock).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return order.ErrCheckoutSKU
			}
			if err != nil {
				return err
			}
			if stock.CampaignOnly {
				return order.ErrCheckoutSKU
			}
			var p struct {
				Name       string
				PriceCents uint32
				Listed     bool
			}
			err = tx.Table("products").Select("name, price_cents, listed").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", line.SKUID).Take(&p).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return order.ErrCheckoutSKU
			}
			if err != nil {
				return err
			}
			if !p.Listed {
				return order.ErrCheckoutSKU
			}
			if p.PriceCents != line.ExpectedPriceCents {
				return order.ErrPriceChanged
			}
			if stock.Available < line.Quantity {
				return order.ErrOutOfStock
			}
			if err := tx.Exec("UPDATE inventory SET available = available - ?, sold = sold + ? WHERE sku_id = ?", line.Quantity, line.Quantity, line.SKUID).Error; err != nil {
				return err
			}
			item := order.CheckoutItem{Item: line.Item, Name: p.Name, UnitPriceCents: p.PriceCents}
			result.Items = append(result.Items, item)
			result.TotalCents += uint64(p.PriceCents) * uint64(line.Quantity)
			items = append(items, checkoutItemRow{result.ID, item})
		}
		if err := tx.Table("checkout_items").Create(&items).Error; err != nil {
			return err
		}
		return tx.Table("checkout_orders").Where("id = ?", result.ID).Update("total_cents", result.TotalCents).Error
	})
	if err != nil {
		return order.CheckoutOrder{}, false, err
	}
	return result, replay, nil
}

func (r *MySQL) ListCheckouts(ctx context.Context, buyer uint64, query order.CheckoutQuery) ([]order.CheckoutOrder, uint64, error) {
	db := r.db.WithContext(ctx)
	statement := db.Table("checkout_orders").Select(checkoutColumns).Where("buyer_id = ?", buyer)
	if query.Before != 0 {
		statement = statement.Where("id < ?", query.Before)
	}
	if query.Status != "" {
		statement = statement.Where("status = ?", query.Status)
	}
	rows := make([]order.CheckoutOrder, 0, query.Limit+1)
	if err := statement.Order("id DESC").Limit(query.Limit + 1).Find(&rows).Error; err != nil {
		return nil, 0, err
	}
	var next uint64
	if len(rows) > query.Limit {
		rows = rows[:query.Limit]
		next = rows[len(rows)-1].ID
	}
	return rows, next, checkoutItems(db, rows)
}

func (r *MySQL) GetCheckout(ctx context.Context, buyerID, id uint64) (order.CheckoutOrder, error) {
	db := r.db.WithContext(ctx)
	orders := make([]order.CheckoutOrder, 1)
	if err := db.Table("checkout_orders").Select(checkoutColumns).Where("buyer_id = ? AND id = ?", buyerID, id).Take(&orders[0]).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return order.CheckoutOrder{}, order.ErrOrderNotFound
		}
		return order.CheckoutOrder{}, err
	}
	// Order items are immutable. Reading them after the owned order needs
	// neither a write lock nor a join against mutable product data.
	if err := checkoutItems(db, orders); err != nil {
		return order.CheckoutOrder{}, err
	}
	return orders[0], nil
}

// ShipDueCheckouts reads an indexed, bounded candidate batch without locks.
// It then takes write locks by primary key (like cancellation), not by the
// shipment queue index. Recheck eligibility at write time: the candidate read
// can race another worker or a buyer cancellation.
func (r *MySQL) ShipDueCheckouts(ctx context.Context, limit int) (int64, error) {
	db := r.db.WithContext(ctx)
	var ids []uint64
	err := db.Table("checkout_orders").
		Where("status = ? AND created_at <= UTC_TIMESTAMP(6) - INTERVAL 15 SECOND", order.CheckoutPendingShipment).
		Order("created_at, id").Limit(limit).Pluck("id", &ids).Error
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	result := db.Exec(`UPDATE checkout_orders FORCE INDEX (PRIMARY)
		SET status = ?, shipped_at = UTC_TIMESTAMP(6)
		WHERE id IN ? AND status = ? AND created_at <= UTC_TIMESTAMP(6) - INTERVAL 15 SECOND
		ORDER BY id`, order.CheckoutShipped, ids, order.CheckoutPendingShipment)
	return result.RowsAffected, result.Error
}

func (r *MySQL) ReceiveCheckout(ctx context.Context, buyerID, id uint64) (order.CheckoutOrder, error) {
	var result order.CheckoutOrder
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owned := func() *gorm.DB {
			return tx.Table("checkout_orders").Where("buyer_id = ? AND id = ?", buyerID, id)
		}
		if err := owned().Select(checkoutColumns).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&result).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return order.ErrOrderNotFound
			}
			return err
		}
		switch result.Status {
		case order.CheckoutShipped:
			if err := owned().Updates(map[string]any{"status": order.CheckoutReceived, "received_at": gorm.Expr("UTC_TIMESTAMP(6)")}).Error; err != nil {
				return err
			}
			if err := owned().Select(checkoutColumns).Take(&result).Error; err != nil {
				return err
			}
		case order.CheckoutReceived:
			// A retry (including a lost response) preserves the original time.
		default:
			return order.ErrCheckoutNotShipped
		}
		rows := []order.CheckoutOrder{result}
		if err := checkoutItems(tx, rows); err != nil {
			return err
		}
		result = rows[0]
		return nil
	})
	if err != nil {
		return order.CheckoutOrder{}, err
	}
	return result, nil
}

// CancelCheckout serializes with shipment on the order row, then restores
// the immutable order quantities in the same SKU lock order as checkout.
func (r *MySQL) CancelCheckout(ctx context.Context, buyerID, id uint64) (order.CheckoutOrder, error) {
	var result order.CheckoutOrder
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		owned := func() *gorm.DB {
			return tx.Table("checkout_orders").Where("buyer_id = ? AND id = ?", buyerID, id)
		}
		if err := owned().Select(checkoutColumns).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&result).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return order.ErrOrderNotFound
			}
			return err
		}
		if result.Status != order.CheckoutPendingShipment && result.Status != order.CheckoutCancelled {
			return order.ErrCheckoutNotCancellable
		}
		rows := []order.CheckoutOrder{result}
		if err := checkoutItems(tx, rows); err != nil {
			return err
		}
		result = rows[0]
		if result.Status == order.CheckoutCancelled {
			return nil // No extra stock credit or timestamp change on retry.
		}
		if len(result.Items) == 0 {
			return fmt.Errorf("checkout %d has no inventory snapshot", id)
		}
		for _, item := range result.Items {
			credit := tx.Exec(`UPDATE inventory SET available = available + ?, sold = sold - ?
				WHERE sku_id = ? AND sold >= ?`, item.Quantity, item.Quantity, item.SKUID, item.Quantity)
			if credit.Error != nil {
				return credit.Error
			}
			if credit.RowsAffected != 1 {
				return fmt.Errorf("cannot restore checkout %d stock for SKU %s", id, item.SKUID)
			}
		}
		if err := owned().Updates(map[string]any{"status": order.CheckoutCancelled, "cancelled_at": gorm.Expr("UTC_TIMESTAMP(6)")}).Error; err != nil {
			return err
		}
		return owned().Select("status, cancelled_at").Take(&result).Error
	})
	if err != nil {
		return order.CheckoutOrder{}, err
	}
	return result, nil
}

func checkoutItems(db *gorm.DB, orders []order.CheckoutOrder) error {
	if len(orders) == 0 {
		return nil
	}
	ids := make([]uint64, 0, len(orders))
	byID := make(map[uint64]int, len(orders))
	for i, o := range orders {
		ids = append(ids, o.ID)
		byID[o.ID] = i
	}
	var items []checkoutItemRow
	if err := db.Table("checkout_items").Where("order_id IN ?", ids).Order("sku_id").Find(&items).Error; err != nil {
		return err
	}
	for _, item := range items {
		i := byID[item.OrderID]
		orders[i].Items = append(orders[i].Items, item.CheckoutItem)
	}
	return nil
}
