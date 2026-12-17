USE flashsale;
SET NAMES utf8mb4;

CREATE TABLE checkout_orders (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    buyer_id BIGINT UNSIGNED NOT NULL,
    request_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    request_hash BINARY(32) NOT NULL,
    total_cents BIGINT UNSIGNED NOT NULL DEFAULT 0,
    created_at DATETIME(6) NOT NULL DEFAULT (UTC_TIMESTAMP(6)),
    UNIQUE KEY ux_checkout_buyer_key (buyer_id, request_key),
    KEY ix_checkout_buyer_id (buyer_id, id)
) ENGINE=InnoDB;

CREATE TABLE checkout_items (
    order_id BIGINT UNSIGNED NOT NULL,
    sku_id VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    name VARCHAR(80) NOT NULL,
    quantity BIGINT NOT NULL CHECK (quantity > 0),
    unit_price_cents INT UNSIGNED NOT NULL CHECK (unit_price_cents > 0),
    PRIMARY KEY (order_id, sku_id),
    FOREIGN KEY (order_id) REFERENCES checkout_orders (id),
    FOREIGN KEY (sku_id) REFERENCES inventory (sku_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

START TRANSACTION;
INSERT INTO inventory (sku_id, available, campaign_only) VALUES
    ('SHOP-DESKMAT', 120, FALSE), ('SHOP-STAND', 80, FALSE);
INSERT INTO products (sku_id, name, description, category, price_cents, display_order) VALUES
    ('SHOP-DESKMAT', '织面桌垫 D80', '细织纹理与防滑底面，适合键鼠办公。', '桌面配件', 3900, 101),
    ('SHOP-STAND', '铝合金支架 S1', '可折叠角度，适合手机或小尺寸平板。', '桌面配件', 5900, 102);
COMMIT;
