package repository

import (
	"context"
	"strconv"
	"time"

	"flashsale/internal/order"
)

func (r *MySQL) Products(ctx context.Context) ([]order.Product, error) {
	return r.products(ctx, nil)
}

func (r *MySQL) products(ctx context.Context, owner *uint64) ([]order.Product, error) {
	var rows []struct {
		order.Product
		MerchantID *uint64
		CampaignID *uint64
		StartsAt   time.Time
		EndsAt     time.Time
	}
	query := r.db.WithContext(ctx).Table("products AS p").
		Select("p.*, COALESCE(a.store_name, '闪购集自营') AS store_name, i.available, i.reserved, i.sold, i.campaign_only, c.id AS campaign_id, c.starts_at, c.ends_at").
		Joins("LEFT JOIN accounts AS a ON a.id = p.merchant_id").
		Joins("JOIN inventory AS i ON i.sku_id = p.sku_id").
		Joins(`LEFT JOIN campaigns AS c ON c.id = (
			SELECT latest.id FROM campaigns AS latest WHERE latest.sku_id = p.sku_id ORDER BY latest.id DESC LIMIT 1
		)`)
	if owner != nil {
		query = query.Where("p.merchant_id = ?", *owner)
	} else {
		query = query.Where("p.listed = TRUE")
	}
	err := query.Order("p.display_order, p.sku_id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	products := make([]order.Product, 0, len(rows))
	for _, row := range rows {
		if row.CampaignID != nil {
			row.Product.Campaign = &order.Campaign{ID: *row.CampaignID, SKUID: row.SKUID, StartsAt: row.StartsAt, EndsAt: row.EndsAt}
		}
		if row.MerchantID != nil {
			row.StoreKey = storefrontStoreKey(*row.MerchantID)
		} else {
			row.StoreKey = storefrontStoreKey(0)
		}
		products = append(products, row.Product)
	}
	return products, nil
}

// This public catalog key is a display identifier, never an authorization credential.
func storefrontStoreKey(owner uint64) string {
	if owner == 0 {
		return "platform"
	}
	return "store-" + strconv.FormatUint(owner, 10)
}

func (r *MySQL) RecentOrders(ctx context.Context, buyerID uint64, limit int) ([]order.Reservation, error) {
	db := r.db.WithContext(ctx)
	var rows []orderRow
	if err := db.Table("orders").Where("buyer_id = ?", buyerID).Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	orders := make([]order.Reservation, 0, len(rows))
	if len(rows) == 0 {
		return orders, nil
	}
	ids := make([]uint64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	var items []orderItemRow
	if err := db.Table("order_items").Where("order_id IN ?", ids).Order("sku_id").Find(&items).Error; err != nil {
		return nil, err
	}
	byOrder := make(map[uint64][]order.Item, len(rows))
	for _, item := range items {
		byOrder[item.OrderID] = append(byOrder[item.OrderID], order.Item{SKUID: item.SKUID, Quantity: item.Quantity})
	}
	for _, row := range rows {
		orders = append(orders, toReservation(row, byOrder[row.ID]))
	}
	return orders, nil
}
