USE flashsale;

CREATE TABLE IF NOT EXISTS merchant_restocks (
    sku_id VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    quantity BIGINT NOT NULL CHECK (quantity BETWEEN 1 AND 1000),
    available_after BIGINT NOT NULL CHECK (available_after >= 0),
    created_at DATETIME(6) NOT NULL DEFAULT (UTC_TIMESTAMP(6)),
    PRIMARY KEY (sku_id, request_key),
    FOREIGN KEY (sku_id) REFERENCES products (sku_id)
) ENGINE=InnoDB;
