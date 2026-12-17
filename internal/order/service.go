package order

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"time"
)

var (
	ErrInvalidOrder        = errors.New("invalid order")
	ErrOutOfStock          = errors.New("stock unavailable")
	ErrNotFound            = errors.New("sku not found")
	ErrOrderNotFound       = errors.New("order not found")
	ErrOrderExpired        = errors.New("order expired")
	ErrIdempotencyConflict = errors.New("idempotency key already used for different items")
	requestKeyFormat       = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)
	skuFormat              = regexp.MustCompile(`^[A-Z0-9_-]{1,48}$`)
)

const (
	Pending   = "PENDING"
	Confirmed = "CONFIRMED"
	Expired   = "EXPIRED"
)

type Item struct {
	SKUID    string `json:"sku_id" gorm:"column:sku_id"`
	Quantity int64  `json:"quantity"`
}

type Request struct {
	BuyerID    uint64 `json:"buyer_id"`
	CampaignID uint64 `json:"-"`
	Items      []Item `json:"items"`
}

// Idempotency is scoped to the authenticated buyer in a real application.
// Here BuyerID is a request field for local demonstration only.
type Idempotency struct {
	Key    string
	Digest [sha256.Size]byte
}

type Reservation struct {
	ID         uint64    `json:"id"`
	BuyerID    uint64    `json:"buyer_id"`
	CampaignID *uint64   `json:"campaign_id,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Items      []Item    `json:"items"`
}

type Inventory struct {
	SKUID        string `json:"sku_id" gorm:"column:sku_id"`
	Available    int64  `json:"available"`
	Reserved     int64  `json:"reserved"`
	Sold         int64  `json:"sold"`
	CampaignOnly bool   `json:"campaign_only"`
}

// Repository receives validated items sorted by SKU; Reserve is atomic.
// Get and Confirm scope by buyer ID; zero is reserved for the trusted local mode.
type Repository interface {
	Products(ctx context.Context) ([]Product, error)
	RecentOrders(ctx context.Context, buyerID uint64, limit int) ([]Reservation, error)
	Reserve(ctx context.Context, req Request, idem Idempotency) (Reservation, bool, error)
	Inventory(ctx context.Context, sku string) (Inventory, error)
	GetCampaign(ctx context.Context, campaignID uint64) (Campaign, error)
	CreateCampaign(ctx context.Context, campaign Campaign) (Campaign, error)
	Get(ctx context.Context, id, buyerID uint64) (Reservation, error)
	Confirm(ctx context.Context, id, buyerID uint64) (Reservation, error)
}

type Service struct{ repo Repository }

func NewService(repo Repository) *Service { return &Service{repo: repo} }

func (s *Service) Reserve(ctx context.Context, req Request, key string) (Reservation, bool, error) {
	normalized, err := normalize(req)
	if err != nil {
		return Reservation{}, false, err
	}
	return s.reserve(ctx, normalized, key, normalized.Items)
}

func (s *Service) reserve(ctx context.Context, req Request, key string, hashInput any) (Reservation, bool, error) {
	var idem Idempotency
	if key != "" {
		if !requestKeyFormat.MatchString(key) {
			return Reservation{}, false, ErrInvalidOrder
		}
		data, err := json.Marshal(hashInput)
		if err != nil {
			return Reservation{}, false, err
		}
		idem = Idempotency{Key: key, Digest: sha256.Sum256(data)}
	}
	return s.repo.Reserve(ctx, req, idem)
}

func (s *Service) Inventory(ctx context.Context, sku string) (Inventory, error) {
	if !skuFormat.MatchString(sku) {
		return Inventory{}, ErrInvalidOrder
	}
	return s.repo.Inventory(ctx, sku)
}

func (s *Service) Get(ctx context.Context, id, buyerID uint64) (Reservation, error) {
	return s.repo.Get(ctx, id, buyerID)
}

func (s *Service) Confirm(ctx context.Context, id, buyerID uint64) (Reservation, error) {
	return s.repo.Confirm(ctx, id, buyerID)
}

func normalize(req Request) (Request, error) {
	const maxLines, maxQuantity = 50, 10000
	if req.BuyerID == 0 || req.CampaignID != 0 || len(req.Items) == 0 || len(req.Items) > maxLines {
		return Request{}, ErrInvalidOrder
	}
	quantities := make(map[string]int64, len(req.Items))
	for _, item := range req.Items {
		if !skuFormat.MatchString(item.SKUID) || item.Quantity < 1 || item.Quantity > maxQuantity {
			return Request{}, ErrInvalidOrder
		}
		quantities[item.SKUID] += item.Quantity
		if quantities[item.SKUID] > maxQuantity {
			return Request{}, ErrInvalidOrder
		}
	}
	req.Items = make([]Item, 0, len(quantities))
	for sku, quantity := range quantities {
		req.Items = append(req.Items, Item{SKUID: sku, Quantity: quantity})
	}
	// Every transaction acquires inventory row locks in the same order.
	sort.Slice(req.Items, func(i, j int) bool { return req.Items[i].SKUID < req.Items[j].SKUID })
	return req, nil
}
