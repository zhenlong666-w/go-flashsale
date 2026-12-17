package repository

import (
	"context"
	"errors"
	"time"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (r *MySQL) CheckMerchantSchema(ctx context.Context) error {
	return r.db.WithContext(ctx).Exec("SELECT merchant_id FROM products LIMIT 0").Error
}

func (r *MySQL) PublishMerchantProduct(ctx context.Context, owner uint64, product order.Product, req order.MerchantRoundRequest) (order.Product, error) {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Serialize publishes from the same merchant across API processes.
		var account struct {
			ID        uint64
			StoreName string
		}
		if err := tx.Table("accounts").Select("id, store_name").Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND role = 'merchant'", owner).Take(&account).Error; err != nil {
			return merchantNotFound(err)
		}
		var count int64
		if err := tx.Table("products").Where("merchant_id = ?", owner).Count(&count).Error; err != nil {
			return err
		}
		if count >= order.MerchantProductLimit {
			return order.ErrMerchantLimit
		}
		if err := tx.Table("inventory").Create(&product.Inventory).Error; err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO products (sku_id, name, description, category, price_cents, display_order, merchant_id)
            VALUES (?, ?, ?, ?, ?, 100, ?)`, product.SKUID, product.Name, product.Description, product.Category, product.PriceCents, owner).Error; err != nil {
			return err
		}
		product.StoreName = account.StoreName
		product.StoreKey = storefrontStoreKey(owner)
		if !product.CampaignOnly {
			return nil
		}
		var now time.Time
		if err := tx.Raw("SELECT UTC_TIMESTAMP(6)").Row().Scan(&now); err != nil {
			return err
		}
		campaign := req.Window(product.SKUID, now)
		if err := tx.Table("campaigns").Create(&campaign).Error; err != nil {
			return err
		}
		product.Campaign = &campaign
		return nil
	})
	if err != nil {
		return order.Product{}, err
	}
	return product, nil
}

func merchantNotFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return order.ErrMerchantProduct
	}
	return err
}

func (r *MySQL) OpenMerchantRound(ctx context.Context, owner uint64, sku string, req order.MerchantRoundRequest) (order.Campaign, error) {
	// Products cannot change owner or sale type. Reject ineligible SKUs
	// with a nonlocking read, without exposing their type to other stores.
	// Keep this outside the transaction: its read view must not predate an
	// earlier round opener that is still holding the inventory lock.
	var listing struct{ CampaignOnly bool }
	err := r.db.WithContext(ctx).Table("products AS p").Select("i.campaign_only").
		Joins("JOIN inventory AS i ON i.sku_id = p.sku_id").
		Where("p.sku_id = ? AND p.merchant_id = ?", sku, owner).Take(&listing).Error
	if err != nil {
		return order.Campaign{}, merchantNotFound(err)
	}
	if !listing.CampaignOnly {
		return order.Campaign{}, order.ErrMerchantRegularProduct
	}
	var campaign order.Campaign
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stock order.Inventory
		if err := tx.Table("inventory").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", sku).Take(&stock).Error; err != nil {
			return err
		}
		if !stock.CampaignOnly {
			return order.ErrMerchantRegularProduct
		}
		var state struct {
			CheckedAt time.Time
			Busy      bool
		}
		if err := tx.Raw(`SELECT UTC_TIMESTAMP(6) AS checked_at,
            EXISTS (SELECT 1 FROM campaigns WHERE sku_id = ? AND ends_at > UTC_TIMESTAMP(6)) AS busy`, sku).Scan(&state).Error; err != nil {
			return err
		}
		if state.Busy || stock.Reserved != 0 {
			return order.ErrMerchantCampaign
		}
		if stock.Available+req.Stock < 1 {
			return order.ErrOutOfStock
		}
		if req.Stock > 0 {
			if err := tx.Exec("UPDATE inventory SET available = available + ? WHERE sku_id = ?", req.Stock, sku).Error; err != nil {
				return err
			}
		}
		campaign = req.Window(sku, state.CheckedAt)
		return tx.Table("campaigns").Create(&campaign).Error
	})
	if err != nil {
		return order.Campaign{}, err
	}
	return campaign, nil
}

func (r *MySQL) MerchantProducts(ctx context.Context, owner uint64) ([]order.Product, error) {
	return r.products(ctx, &owner)
}

func (r *MySQL) MerchantOrders(ctx context.Context, owner uint64) ([]order.MerchantOrder, error) {
	orders := make([]order.MerchantOrder, 0)
	err := r.db.WithContext(ctx).Raw(`SELECT o.id, p.sku_id, p.name, p.price_cents, o.status, o.created_at
        FROM products p JOIN campaigns c ON c.sku_id = p.sku_id JOIN orders o ON o.campaign_id = c.id
        WHERE p.merchant_id = ? ORDER BY o.id DESC LIMIT 30`, owner).Scan(&orders).Error
	return orders, err
}

// Select distinct order IDs before limiting, then load only this merchant's
// snapshot lines. A single statement keeps the result consistent without locks.
func (r *MySQL) MerchantCheckouts(ctx context.Context, owner uint64) ([]order.MerchantCheckout, error) {
	rows := []struct {
		OrderID            uint64
		Status             order.CheckoutStatus
		CreatedAt          time.Time
		order.CheckoutItem `gorm:"embedded"`
	}{}
	if err := r.db.WithContext(ctx).Raw(`WITH recent AS (
		SELECT DISTINCT i.order_id FROM products p JOIN checkout_items i ON i.sku_id = p.sku_id
		WHERE p.merchant_id = ? ORDER BY i.order_id DESC LIMIT 30
	)
	SELECT o.id AS order_id, o.status, o.created_at, i.sku_id, i.name, i.quantity, i.unit_price_cents
	FROM recent JOIN checkout_orders o ON o.id = recent.order_id
	JOIN checkout_items i ON i.order_id = o.id JOIN products p ON p.sku_id = i.sku_id AND p.merchant_id = ?
	ORDER BY o.id DESC, i.sku_id`, owner, owner).Scan(&rows).Error; err != nil {
		return nil, err
	}
	result := make([]order.MerchantCheckout, 0, 30)
	for _, row := range rows {
		if len(result) == 0 || result[len(result)-1].OrderID != row.OrderID {
			result = append(result, order.MerchantCheckout{OrderID: row.OrderID, Status: row.Status, CreatedAt: row.CreatedAt})
		}
		entry := &result[len(result)-1]
		entry.Items = append(entry.Items, row.CheckoutItem)
		entry.ShopCents += uint64(row.UnitPriceCents) * uint64(row.Quantity)
	}
	return result, nil
}
