package order

import "context"

// Product is the demo storefront's catalog entry, not a payment quote.
type Product struct {
	Inventory
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Category    string    `json:"category"`
	StoreName   string    `json:"store_name"`
	StoreKey    string    `json:"store_key" gorm:"-"`
	PriceCents  uint      `json:"price_cents"`
	Listed      bool      `json:"listed"`
	Campaign    *Campaign `json:"campaign" gorm:"-"`
}

func (s *Service) Products(ctx context.Context) ([]Product, error) {
	return s.repo.Products(ctx)
}

func (s *Service) RecentOrders(ctx context.Context, buyerID uint64) ([]Reservation, error) {
	if buyerID == 0 {
		return nil, ErrInvalidOrder
	}
	return s.repo.RecentOrders(ctx, buyerID, 30)
}
