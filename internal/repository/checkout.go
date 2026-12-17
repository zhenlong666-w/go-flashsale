package repository

import (
	"bytes"
	"context"
	"errors"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const checkoutColumns = "id, total_cents, created_at, status, shipped_at, received_at"

type checkoutItemRow struct {
	OrderID            uint64
	order.CheckoutItem `gorm:"embedded"`
}

// CheckCheckoutSchema validates the columns used by checkout and fulfillment
// without reading order data or modifying the database.
func (r *MySQL) CheckCheckoutSchema(ctx context.Context) error {
	return r.db.WithContext(ctx).Exec(`SELECT o.id, o.buyer_id, o.request_key, o.request_hash,
        o.total_cents, o.created_at, o.status, o.shipped_at, o.received_at,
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
			}
			err = tx.Table("products").Select("name, price_cents").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", line.SKUID).Take(&p).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return order.ErrCheckoutSKU
			}
			if err != nil {
				return err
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

func (r *MySQL) RecentCheckouts(ctx context.Context, buyer uint64, limit int) ([]order.CheckoutOrder, error) {
	db := r.db.WithContext(ctx)
	rows := make([]order.CheckoutOrder, 0)
	if err := db.Table("checkout_orders").Select(checkoutColumns).Where("buyer_id = ?", buyer).Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, checkoutItems(db, rows)
}

// ShipDueCheckouts advances a bounded, ordered batch. InnoDB rechecks the
// pending predicate under its write lock, so a competing worker cannot stamp
// the same order again. The queue is durable across API restarts.
func (r *MySQL) ShipDueCheckouts(ctx context.Context, limit int) (int64, error) {
	result := r.db.WithContext(ctx).Exec(`UPDATE checkout_orders
        SET status = ?, shipped_at = UTC_TIMESTAMP(6)
        WHERE status = ? AND created_at <= UTC_TIMESTAMP(6) - INTERVAL 15 SECOND
        ORDER BY created_at, id LIMIT ?`, order.CheckoutShipped, order.CheckoutPendingShipment, limit)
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
