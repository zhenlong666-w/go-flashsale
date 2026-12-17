USE flashsale;

ALTER TABLE inventory ADD COLUMN campaign_only BOOLEAN NOT NULL DEFAULT FALSE;

CREATE TABLE campaigns (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    sku_id VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    starts_at DATETIME(6) NOT NULL,
    ends_at DATETIME(6) NOT NULL,
    CHECK (starts_at < ends_at),
    FOREIGN KEY (sku_id) REFERENCES inventory (sku_id)
) ENGINE=InnoDB;

ALTER TABLE orders
    ADD COLUMN campaign_id BIGINT UNSIGNED NULL,
    ADD FOREIGN KEY (campaign_id) REFERENCES campaigns (id);

CREATE TABLE campaign_claims (
    campaign_id BIGINT UNSIGNED NOT NULL,
    buyer_id BIGINT UNSIGNED NOT NULL,
    order_id BIGINT UNSIGNED NULL,
    PRIMARY KEY (campaign_id, buyer_id),
    FOREIGN KEY (campaign_id) REFERENCES campaigns (id),
    FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB;

INSERT INTO inventory (sku_id, available, campaign_only) VALUES ('FLASH-KEYBOARD', 10, TRUE);
