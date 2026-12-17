package order

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrMerchantProduct            = errors.New("merchant product not found")
	ErrMerchantCampaign           = errors.New("another round is scheduled or still has reservations")
	ErrMerchantRegularProduct     = errors.New("regular product cannot open a flash sale round")
	ErrMerchantFlashSaleProduct   = errors.New("flash sale stock can only be added when opening a round")
	ErrMerchantListingNotEditable = errors.New("flash sale listing cannot be edited")
	ErrMerchantPriceNotEditable   = errors.New("flash sale price cannot be edited")
	ErrMerchantLimit              = errors.New("merchant catalog limit reached")
)

const MerchantProductLimit = 20
const maxMerchantPriceCents = 9999999

type MerchantRoundRequest struct {
	DelayMinutes    int   `json:"delay_minutes"`
	DurationMinutes int   `json:"duration_minutes"`
	Stock           int64 `json:"stock"`
}

func (r MerchantRoundRequest) valid(minimum int64) bool {
	return r.DelayMinutes >= 0 && r.DelayMinutes <= 1440 && r.DurationMinutes >= 1 &&
		r.DurationMinutes <= 1440 && r.Stock >= minimum && r.Stock <= 1000
}

// Window takes database UTC time after the repository acquires its locks.
func (r MerchantRoundRequest) Window(sku string, now time.Time) Campaign {
	start := now.Add(time.Duration(r.DelayMinutes) * time.Minute)
	return Campaign{SKUID: sku, StartsAt: start, EndsAt: start.Add(time.Duration(r.DurationMinutes) * time.Minute)}
}

type MerchantProductRequest struct {
	SaleType    string `json:"sale_type"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	PriceCents  uint   `json:"price_cents"`
	MerchantRoundRequest
}

type MerchantListingRequest struct {
	Listed *bool `json:"listed"`
}

type MerchantListing struct {
	SKUID  string `json:"sku_id"`
	Listed bool   `json:"listed"`
}

type MerchantPriceRequest struct {
	ExpectedPriceCents uint `json:"expected_price_cents"`
	PriceCents         uint `json:"price_cents"`
}

type MerchantPrice struct {
	SKUID      string `json:"sku_id"`
	PriceCents uint   `json:"price_cents"`
}

type RestockReceipt struct {
	SKUID          string `json:"sku_id" gorm:"column:sku_id"`
	Quantity       int64  `json:"quantity"`
	AvailableAfter int64  `json:"available_after"`
}

type MerchantOrder struct {
	ID         uint64    `json:"id,string" gorm:"column:id"`
	SKUID      string    `json:"sku_id" gorm:"column:sku_id"`
	Name       string    `json:"name"`
	PriceCents uint      `json:"price_cents"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

// MerchantCheckout is the shop's slice of a checkout. Status describes the
// entire checkout; OrderID identifies it but does not confer buyer access.
type MerchantCheckout struct {
	OrderID   uint64         `json:"order_id,string"`
	Status    CheckoutStatus `json:"status"`
	CreatedAt time.Time      `json:"created_at"`
	ShopCents uint64         `json:"shop_cents"`
	Items     []CheckoutItem `json:"items"`
}

type MerchantRepository interface {
	PublishMerchantProduct(context.Context, uint64, Product, MerchantRoundRequest) (Product, error)
	OpenMerchantRound(context.Context, uint64, string, MerchantRoundRequest) (Campaign, error)
	RestockMerchantProduct(context.Context, uint64, string, int64, string) (RestockReceipt, bool, error)
	SetMerchantListing(context.Context, uint64, string, bool) (MerchantListing, error)
	SetMerchantPrice(context.Context, uint64, string, MerchantPriceRequest) (MerchantPrice, error)
	MerchantProducts(context.Context, uint64) ([]Product, error)
	MerchantOrders(context.Context, uint64) ([]MerchantOrder, error)
	MerchantCheckouts(context.Context, uint64, CheckoutQuery) ([]MerchantCheckout, uint64, error)
}

type MerchantService struct{ repo MerchantRepository }

func NewMerchantService(repo MerchantRepository) *MerchantService {
	return &MerchantService{repo: repo}
}

func (s *MerchantService) Publish(ctx context.Context, owner uint64, req MerchantProductRequest) (Product, error) {
	name, category, description := strings.TrimSpace(req.Name), strings.TrimSpace(req.Category), strings.TrimSpace(req.Description)
	if owner == 0 || !catalogText(name, 1, 80) || !catalogText(category, 1, 24) || !catalogText(description, 1, 200) ||
		req.PriceCents < 1 || req.PriceCents > maxMerchantPriceCents {
		return Product{}, ErrInvalidOrder
	}
	var campaignOnly bool
	switch req.SaleType {
	case "", "flash_sale": // Preserve the original publish contract.
		campaignOnly = true
		if !req.MerchantRoundRequest.valid(1) {
			return Product{}, ErrInvalidOrder
		}
	case "regular":
		if req.Stock < 1 || req.Stock > 1000 || req.DelayMinutes != 0 || req.DurationMinutes != 0 {
			return Product{}, ErrInvalidOrder
		}
	default:
		return Product{}, ErrInvalidOrder
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Product{}, err
	}
	sku := "SHOP-" + strings.ToUpper(hex.EncodeToString(nonce[:]))
	return s.repo.PublishMerchantProduct(ctx, owner, Product{
		Inventory: Inventory{SKUID: sku, Available: req.Stock, CampaignOnly: campaignOnly},
		Name:      name, Category: category, Description: description, PriceCents: req.PriceCents, Listed: true,
	}, req.MerchantRoundRequest)
}

func catalogText(value string, min, max int) bool {
	n := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && n >= min && n <= max && strings.IndexFunc(value, unicode.IsControl) < 0
}

func (s *MerchantService) OpenRound(ctx context.Context, owner uint64, sku string, req MerchantRoundRequest) (Campaign, error) {
	if owner == 0 || !skuFormat.MatchString(sku) || !req.valid(0) {
		return Campaign{}, ErrInvalidOrder
	}
	return s.repo.OpenMerchantRound(ctx, owner, sku, req)
}

func (s *MerchantService) Restock(ctx context.Context, owner uint64, sku string, quantity int64, key string) (RestockReceipt, bool, error) {
	if owner == 0 || !skuFormat.MatchString(sku) || quantity < 1 || quantity > 1000 || !requestKeyFormat.MatchString(key) {
		return RestockReceipt{}, false, ErrInvalidOrder
	}
	return s.repo.RestockMerchantProduct(ctx, owner, sku, quantity, key)
}

func (s *MerchantService) SetPrice(ctx context.Context, owner uint64, sku string, req MerchantPriceRequest) (MerchantPrice, error) {
	if owner == 0 || !skuFormat.MatchString(sku) || req.ExpectedPriceCents < 1 || req.ExpectedPriceCents > maxMerchantPriceCents ||
		req.PriceCents < 1 || req.PriceCents > maxMerchantPriceCents {
		return MerchantPrice{}, ErrInvalidOrder
	}
	return s.repo.SetMerchantPrice(ctx, owner, sku, req)
}

func (s *MerchantService) SetListing(ctx context.Context, owner uint64, sku string, req MerchantListingRequest) (MerchantListing, error) {
	if owner == 0 || !skuFormat.MatchString(sku) || req.Listed == nil {
		return MerchantListing{}, ErrInvalidOrder
	}
	return s.repo.SetMerchantListing(ctx, owner, sku, *req.Listed)
}

func (s *MerchantService) Products(ctx context.Context, owner uint64) ([]Product, error) {
	return s.repo.MerchantProducts(ctx, owner)
}

func (s *MerchantService) Orders(ctx context.Context, owner uint64) ([]MerchantOrder, error) {
	return s.repo.MerchantOrders(ctx, owner)
}

func (s *MerchantService) Checkouts(ctx context.Context, owner uint64, query CheckoutQuery) ([]MerchantCheckout, uint64, error) {
	query, ok := query.normalized()
	if owner == 0 || !ok {
		return nil, 0, ErrInvalidOrder
	}
	return s.repo.MerchantCheckouts(ctx, owner, query)
}
