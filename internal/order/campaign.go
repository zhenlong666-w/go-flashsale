package order

import (
	"context"
	"errors"
	"time"
)

var (
	ErrCampaignNotFound   = errors.New("campaign not found")
	ErrCampaignInactive   = errors.New("campaign is not active")
	ErrCampaignSKU        = errors.New("sku is not dedicated campaign stock")
	ErrCampaignBuyerLimit = errors.New("buyer already holds a campaign order")
)

type CampaignRequest struct {
	SKUID    string    `json:"sku_id"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

type Campaign struct {
	ID       uint64    `json:"id"`
	SKUID    string    `json:"sku_id" gorm:"column:sku_id"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

func (s *Service) CreateCampaign(ctx context.Context, req CampaignRequest) (Campaign, error) {
	starts := req.StartsAt.UTC().Truncate(time.Microsecond)
	ends := req.EndsAt.UTC().Truncate(time.Microsecond)
	if !skuFormat.MatchString(req.SKUID) || starts.Year() < 1000 || ends.Year() > 9999 || !starts.Before(ends) {
		return Campaign{}, ErrInvalidOrder
	}
	return s.repo.CreateCampaign(ctx, Campaign{SKUID: req.SKUID, StartsAt: starts, EndsAt: ends})
}

func (s *Service) GetCampaign(ctx context.Context, campaignID uint64) (Campaign, error) {
	if campaignID == 0 {
		return Campaign{}, ErrInvalidOrder
	}
	return s.repo.GetCampaign(ctx, campaignID)
}

func (s *Service) ReserveCampaign(ctx context.Context, campaignID, buyerID uint64, key string) (Reservation, bool, error) {
	if campaignID == 0 || buyerID == 0 {
		return Reservation{}, false, ErrInvalidOrder
	}
	// Distinct from the array used for regular order hashes. The same key
	// cannot be reused for a different campaign or regular order.
	hash := struct {
		CampaignID uint64 `json:"campaign_id"`
	}{campaignID}
	return s.reserve(ctx, Request{BuyerID: buyerID, CampaignID: campaignID}, key, hash)
}
