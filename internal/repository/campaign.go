package repository

import (
	"context"
	"errors"
	"fmt"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (r *MySQL) CreateCampaign(ctx context.Context, campaign order.Campaign) (order.Campaign, error) {
	stock, err := r.Inventory(ctx, campaign.SKUID)
	if err != nil {
		return order.Campaign{}, err
	}
	if !stock.CampaignOnly {
		return order.Campaign{}, order.ErrCampaignSKU
	}
	// The legacy trusted-local route may only open rounds on non-merchant inventory.
	var owned int64
	if err := r.db.WithContext(ctx).Table("products").Where("sku_id = ? AND merchant_id IS NOT NULL", campaign.SKUID).Count(&owned).Error; err != nil {
		return order.Campaign{}, err
	}
	if owned > 0 {
		return order.Campaign{}, order.ErrMerchantProduct
	}
	err = r.db.WithContext(ctx).Table("campaigns").Create(&campaign).Error
	return campaign, err
}

func (r *MySQL) GetCampaign(ctx context.Context, campaignID uint64) (order.Campaign, error) {
	var campaign order.Campaign
	err := r.db.WithContext(ctx).Table("campaigns").Where("id = ?", campaignID).Take(&campaign).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return campaign, order.ErrCampaignNotFound
	}
	return campaign, err
}

func claimCampaign(tx *gorm.DB, campaignID, buyerID uint64) (order.Campaign, error) {
	var row struct {
		order.Campaign
		Active bool
	}
	err := tx.Table("campaigns").
		Select("id, sku_id, starts_at, ends_at, (UTC_TIMESTAMP(6) >= starts_at AND UTC_TIMESTAMP(6) < ends_at) AS active").
		Where("id = ?", campaignID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return order.Campaign{}, order.ErrCampaignNotFound
	}
	if err != nil {
		return order.Campaign{}, err
	}
	if !row.Active {
		return order.Campaign{}, order.ErrCampaignInactive
	}
	// The primary key works across instances. Claim before inventory, just
	// like the expiration path, which removes a claim before releasing stock.
	if err := tx.Exec(`INSERT INTO campaign_claims (campaign_id, buyer_id)
		VALUES (?, ?) ON DUPLICATE KEY UPDATE buyer_id = buyer_id`, campaignID, buyerID).Error; err != nil {
		return order.Campaign{}, err
	}
	var claim struct{ OrderID *uint64 }
	if err := tx.Table("campaign_claims").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("campaign_id = ? AND buyer_id = ?", campaignID, buyerID).Take(&claim).Error; err != nil {
		return order.Campaign{}, err
	}
	if claim.OrderID != nil {
		return order.Campaign{}, order.ErrCampaignBuyerLimit
	}
	return row.Campaign, nil
}

func finishCampaignClaim(tx *gorm.DB, row orderRow) error {
	res := tx.Exec("UPDATE campaign_claims SET order_id = ? WHERE campaign_id = ? AND buyer_id = ? AND order_id IS NULL", row.ID, *row.CampaignID, row.BuyerID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("could not link campaign claim to order %d", row.ID)
	}
	return nil
}

func releaseCampaignClaim(tx *gorm.DB, row orderRow) error {
	res := tx.Exec("DELETE FROM campaign_claims WHERE campaign_id = ? AND buyer_id = ? AND order_id = ?", *row.CampaignID, row.BuyerID, row.ID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return fmt.Errorf("missing campaign claim for order %d", row.ID)
	}
	return nil
}
