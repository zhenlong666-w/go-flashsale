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
	if err := r.db.WithContext(ctx).Exec("SELECT merchant_id, listed FROM products LIMIT 0").Error; err != nil {
		return err
	}
	return r.db.WithContext(ctx).Exec("SELECT sku_id, request_key, quantity, available_after FROM merchant_restocks LIMIT 0").Error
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

// Ownership and sale type are immutable. Read them without taking product
// locks or establishing a transaction snapshot before locking inventory.
func (r *MySQL) merchantSaleType(ctx context.Context, owner uint64, sku string) (bool, error) {
	var listing struct{ CampaignOnly bool }
	err := r.db.WithContext(ctx).Table("products AS p").Select("i.campaign_only").
		Joins("JOIN inventory AS i ON i.sku_id = p.sku_id").
		Where("p.sku_id = ? AND p.merchant_id = ?", sku, owner).Take(&listing).Error
	return listing.CampaignOnly, merchantNotFound(err)
}

func (r *MySQL) OpenMerchantRound(ctx context.Context, owner uint64, sku string, req order.MerchantRoundRequest) (order.Campaign, error) {
	campaignOnly, err := r.merchantSaleType(ctx, owner, sku)
	if err != nil {
		return order.Campaign{}, err
	}
	if !campaignOnly {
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

func (r *MySQL) RestockMerchantProduct(ctx context.Context, owner uint64, sku string, quantity int64, key string) (order.RestockReceipt, bool, error) {
	campaignOnly, err := r.merchantSaleType(ctx, owner, sku)
	if err != nil {
		return order.RestockReceipt{}, false, err
	}
	if campaignOnly {
		return order.RestockReceipt{}, false, order.ErrMerchantFlashSaleProduct
	}
	var receipt order.RestockReceipt
	var replay bool
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var stock order.Inventory
		if err := tx.Table("inventory").Clauses(clause.Locking{Strength: "UPDATE"}).Where("sku_id = ?", sku).Take(&stock).Error; err != nil {
			return merchantNotFound(err)
		}
		if stock.CampaignOnly {
			return order.ErrMerchantFlashSaleProduct
		}
		// The first consistent read is after the inventory lock: a concurrent
		// winner, whether from this process or another, is visible here.
		err := tx.Table("merchant_restocks").Select("sku_id, quantity, available_after").
			Where("sku_id = ? AND request_key = ?", sku, key).Take(&receipt).Error
		switch {
		case err == nil:
			if receipt.Quantity != quantity {
				return order.ErrIdempotencyConflict
			}
			replay = true
			return nil
		case !errors.Is(err, gorm.ErrRecordNotFound):
			return err
		}
		if err := tx.Exec("UPDATE inventory SET available = available + ? WHERE sku_id = ?", quantity, sku).Error; err != nil {
			return err
		}
		receipt = order.RestockReceipt{SKUID: sku, Quantity: quantity, AvailableAfter: stock.Available + quantity}
		return tx.Exec(`INSERT INTO merchant_restocks (sku_id, request_key, quantity, available_after)
			VALUES (?, ?, ?, ?)`, sku, key, quantity, receipt.AvailableAfter).Error
	})
	if err != nil {
		return order.RestockReceipt{}, false, err
	}
	return receipt, replay, nil
}

func (r *MySQL) SetMerchantListing(ctx context.Context, owner uint64, sku string, listed bool) (order.MerchantListing, error) {
	campaignOnly, err := r.merchantSaleType(ctx, owner, sku)
	if err != nil {
		return order.MerchantListing{}, err
	}
	if campaignOnly {
		return order.MerchantListing{}, order.ErrMerchantListingNotEditable
	}
	// UPDATE takes the same product row lock as checkout, without taking any
	// inventory lock. Ownership and sale type cannot change after publication.
	if err := r.db.WithContext(ctx).Table("products").Where("sku_id = ? AND merchant_id = ?", sku, owner).Update("listed", listed).Error; err != nil {
		return order.MerchantListing{}, err
	}
	return order.MerchantListing{SKUID: sku, Listed: listed}, nil
}

func (r *MySQL) SetMerchantPrice(ctx context.Context, owner uint64, sku string, req order.MerchantPriceRequest) (order.MerchantPrice, error) {
	campaignOnly, err := r.merchantSaleType(ctx, owner, sku)
	if err != nil {
		return order.MerchantPrice{}, err
	}
	if campaignOnly {
		return order.MerchantPrice{}, order.ErrMerchantPriceNotEditable
	}
	// Checkout locks inventory before products. Take only the product lock,
	// so the new price and checkout's price check have a consistent order.
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var listing struct{ PriceCents uint }
		if err := tx.Table("products").Select("price_cents").Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("sku_id = ? AND merchant_id = ?", sku, owner).Take(&listing).Error; err != nil {
			return merchantNotFound(err)
		}
		if listing.PriceCents != req.ExpectedPriceCents {
			return order.ErrPriceChanged
		}
		if listing.PriceCents == req.PriceCents {
			return nil
		}
		return tx.Table("products").Where("sku_id = ? AND merchant_id = ?", sku, owner).
			Update("price_cents", req.PriceCents).Error
	})
	if err != nil {
		return order.MerchantPrice{}, err
	}
	return order.MerchantPrice{SKUID: sku, PriceCents: req.PriceCents}, nil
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

// Page distinct order IDs after scoping to the merchant. The same statement
// then loads only this merchant's snapshots, so status and page membership
// come from the same consistent read. The lookahead may contain multiple lines.
func (r *MySQL) MerchantCheckouts(ctx context.Context, owner uint64, query order.CheckoutQuery) ([]order.MerchantCheckout, uint64, error) {
	rows := []struct {
		OrderID            uint64
		Status             order.CheckoutStatus
		CreatedAt          time.Time
		order.CheckoutItem `gorm:"embedded"`
	}{}
	candidate := `SELECT DISTINCT i.order_id FROM products p JOIN checkout_items i ON i.sku_id = p.sku_id`
	if query.Status != "" {
		candidate += ` JOIN checkout_orders c ON c.id = i.order_id`
	}
	candidate += ` WHERE p.merchant_id = ?`
	args := []any{owner}
	if query.Before != 0 {
		candidate += ` AND i.order_id < ?`
		args = append(args, query.Before)
	}
	if query.Status != "" {
		candidate += ` AND c.status = ?`
		args = append(args, query.Status)
	}
	args = append(args, query.Limit+1, owner)
	if err := r.db.WithContext(ctx).Raw(`WITH page AS (`+candidate+` ORDER BY i.order_id DESC LIMIT ?)
	SELECT o.id AS order_id, o.status, o.created_at, i.sku_id, i.name, i.quantity, i.unit_price_cents
	FROM page JOIN checkout_orders o ON o.id = page.order_id
	JOIN checkout_items i ON i.order_id = o.id JOIN products p ON p.sku_id = i.sku_id AND p.merchant_id = ?
	ORDER BY o.id DESC, i.sku_id`, args...).Scan(&rows).Error; err != nil {
		return nil, 0, err
	}
	result := make([]order.MerchantCheckout, 0, query.Limit)
	for _, row := range rows {
		if len(result) == 0 || result[len(result)-1].OrderID != row.OrderID {
			if len(result) == query.Limit {
				return result, result[len(result)-1].OrderID, nil
			}
			result = append(result, order.MerchantCheckout{OrderID: row.OrderID, Status: row.Status, CreatedAt: row.CreatedAt})
		}
		entry := &result[len(result)-1]
		entry.Items = append(entry.Items, row.CheckoutItem)
		entry.ShopCents += uint64(row.UnitPriceCents) * uint64(row.Quantity)
	}
	return result, 0, nil
}
