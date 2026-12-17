USE flashsale;

-- Give orders created by the previous version the same 15-minute checkout window.
ALTER TABLE orders ADD COLUMN expires_at DATETIME(6) NULL;
UPDATE orders SET expires_at = created_at + INTERVAL 15 MINUTE;
ALTER TABLE orders
    MODIFY expires_at DATETIME(6) NOT NULL,
    ADD CONSTRAINT chk_order_status CHECK (status IN ('PENDING', 'CONFIRMED', 'EXPIRED')),
    ADD INDEX idx_orders_expiry (status, expires_at, id);
