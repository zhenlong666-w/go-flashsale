USE flashsale;

ALTER TABLE checkout_orders
    DROP CHECK ck_checkout_fulfillment,
    MODIFY COLUMN status ENUM('pending_shipment', 'shipped', 'received', 'cancelled') NOT NULL DEFAULT 'pending_shipment',
    ADD COLUMN cancelled_at DATETIME(6) NULL,
    ADD CONSTRAINT ck_checkout_lifecycle CHECK (
        (status = 'pending_shipment' AND shipped_at IS NULL AND received_at IS NULL AND cancelled_at IS NULL) OR
        (status = 'shipped' AND shipped_at IS NOT NULL AND received_at IS NULL AND cancelled_at IS NULL) OR
        (status = 'received' AND shipped_at IS NOT NULL AND received_at IS NOT NULL AND cancelled_at IS NULL) OR
        (status = 'cancelled' AND shipped_at IS NULL AND received_at IS NULL AND cancelled_at IS NOT NULL)
    );
