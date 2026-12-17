package repository

import (
	"bytes"

	"flashsale/internal/order"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func lockRequest(tx *gorm.DB, buyer uint64, idem order.Idempotency) (*uint64, error) {
	// Claim the unique buyer/key row before touching inventory. The duplicate
	// path never changes the digest; whichever transaction wins claims the key.
	if err := tx.Exec(`INSERT INTO order_requests (buyer_id, request_key, request_hash)
		VALUES (?, ?, ?) ON DUPLICATE KEY UPDATE request_key = request_key`, buyer, idem.Key, idem.Digest[:]).Error; err != nil {
		return nil, err
	}
	var row struct {
		OrderID     *uint64
		RequestHash []byte
	}
	if err := tx.Table("order_requests").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("buyer_id = ? AND request_key = ?", buyer, idem.Key).Take(&row).Error; err != nil {
		return nil, err
	}
	if !bytes.Equal(row.RequestHash, idem.Digest[:]) {
		return nil, order.ErrIdempotencyConflict
	}
	return row.OrderID, nil
}
