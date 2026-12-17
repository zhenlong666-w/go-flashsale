package order

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"sort"
	"time"
)

var (
	ErrCheckoutSKU            = errors.New("SKU is not a regular storefront product")
	ErrPriceChanged           = errors.New("catalog price changed")
	ErrCheckoutNotShipped     = errors.New("checkout order not shipped")
	ErrCheckoutNotCancellable = errors.New("checkout order cannot be cancelled after shipment")
)

type CartLine struct {
	Item
	ExpectedPriceCents uint32 `json:"expected_price_cents"`
}

type CheckoutItem struct {
	Item
	Name           string `json:"name"`
	UnitPriceCents uint32 `json:"unit_price_cents"`
}

type CheckoutStatus string

const (
	CheckoutPendingShipment CheckoutStatus = "pending_shipment"
	CheckoutShipped         CheckoutStatus = "shipped"
	CheckoutReceived        CheckoutStatus = "received"
	CheckoutCancelled       CheckoutStatus = "cancelled"
)

type CheckoutOrder struct {
	ID          uint64         `json:"id"`
	CreatedAt   time.Time      `json:"created_at"`
	Status      CheckoutStatus `json:"status"`
	ShippedAt   *time.Time     `json:"shipped_at,omitempty"`
	ReceivedAt  *time.Time     `json:"received_at,omitempty"`
	CancelledAt *time.Time     `json:"cancelled_at,omitempty"`
	TotalCents  uint64         `json:"total_cents"`
	Items       []CheckoutItem `json:"items" gorm:"-"`
}

const MaxCheckoutPage = 30

type CheckoutQuery struct {
	Status CheckoutStatus
	Before uint64 // Exclusive order ID; zero starts at the latest order.
	Limit  int    // Zero uses MaxCheckoutPage.
}

type CheckoutRepository interface {
	Checkout(context.Context, uint64, []CartLine, Idempotency) (CheckoutOrder, bool, error)
	ListCheckouts(context.Context, uint64, CheckoutQuery) ([]CheckoutOrder, uint64, error)
	GetCheckout(context.Context, uint64, uint64) (CheckoutOrder, error)
	ReceiveCheckout(context.Context, uint64, uint64) (CheckoutOrder, error)
	CancelCheckout(context.Context, uint64, uint64) (CheckoutOrder, error)
}

type CheckoutService struct{ repo CheckoutRepository }

func NewCheckoutService(repo CheckoutRepository) *CheckoutService { return &CheckoutService{repo} }

func (s *CheckoutService) Submit(ctx context.Context, buyerID uint64, lines []CartLine, key string) (CheckoutOrder, bool, error) {
	if buyerID == 0 || !requestKeyFormat.MatchString(key) || len(lines) == 0 || len(lines) > 20 {
		return CheckoutOrder{}, false, ErrInvalidOrder
	}
	lines = append([]CartLine(nil), lines...)
	sort.Slice(lines, func(i, j int) bool { return lines[i].SKUID < lines[j].SKUID })
	for i, line := range lines {
		if !skuFormat.MatchString(line.SKUID) || line.Quantity < 1 || line.Quantity > 10 || line.ExpectedPriceCents == 0 || (i > 0 && lines[i-1].SKUID == line.SKUID) {
			return CheckoutOrder{}, false, ErrInvalidOrder
		}
	}
	data, err := json.Marshal(lines)
	if err != nil {
		return CheckoutOrder{}, false, err
	}
	return s.repo.Checkout(ctx, buyerID, lines, Idempotency{Key: key, Digest: sha256.Sum256(data)})
}

func (query CheckoutQuery) normalized() (CheckoutQuery, bool) {
	if query.Limit < 0 || query.Limit > MaxCheckoutPage {
		return CheckoutQuery{}, false
	}
	switch query.Status {
	case "", CheckoutPendingShipment, CheckoutShipped, CheckoutReceived, CheckoutCancelled:
	default:
		return CheckoutQuery{}, false
	}
	if query.Limit == 0 {
		query.Limit = MaxCheckoutPage
	}
	return query, true
}

func (s *CheckoutService) List(ctx context.Context, buyerID uint64, query CheckoutQuery) ([]CheckoutOrder, uint64, error) {
	query, ok := query.normalized()
	if buyerID == 0 || !ok {
		return nil, 0, ErrInvalidOrder
	}
	return s.repo.ListCheckouts(ctx, buyerID, query)
}

func (s *CheckoutService) Get(ctx context.Context, buyerID, id uint64) (CheckoutOrder, error) {
	if buyerID == 0 || id == 0 {
		return CheckoutOrder{}, ErrInvalidOrder
	}
	return s.repo.GetCheckout(ctx, buyerID, id)
}

func (s *CheckoutService) Receive(ctx context.Context, buyerID, id uint64) (CheckoutOrder, error) {
	if buyerID == 0 || id == 0 {
		return CheckoutOrder{}, ErrInvalidOrder
	}
	return s.repo.ReceiveCheckout(ctx, buyerID, id)
}

func (s *CheckoutService) Cancel(ctx context.Context, buyerID, id uint64) (CheckoutOrder, error) {
	if buyerID == 0 || id == 0 {
		return CheckoutOrder{}, ErrInvalidOrder
	}
	return s.repo.CancelCheckout(ctx, buyerID, id)
}
