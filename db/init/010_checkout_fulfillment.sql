USE flashsale;

ALTER TABLE checkout_orders
    ADD COLUMN status ENUM('pending_shipment', 'shipped', 'received') NOT NULL DEFAULT 'pending_shipment',
    ADD COLUMN shipped_at DATETIME(6) NULL,
    ADD COLUMN received_at DATETIME(6) NULL,
    ADD KEY ix_checkout_shipment_queue (status, created_at, id),
    ADD CONSTRAINT ck_checkout_fulfillment CHECK (
        (status = 'pending_shipment' AND shipped_at IS NULL AND received_at IS NULL) OR
        (status = 'shipped' AND shipped_at IS NOT NULL AND received_at IS NULL) OR
        (status = 'received' AND shipped_at IS NOT NULL AND received_at IS NOT NULL)
    );
