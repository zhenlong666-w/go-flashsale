USE flashsale;
SET NAMES utf8mb4;

CREATE TABLE products (
    sku_id VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
    name VARCHAR(80) NOT NULL,
    description VARCHAR(200) NOT NULL,
    category VARCHAR(24) NOT NULL,
    price_cents INT UNSIGNED NOT NULL,
    display_order SMALLINT UNSIGNED NOT NULL,
    FOREIGN KEY (sku_id) REFERENCES inventory (sku_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO inventory (sku_id, available, campaign_only) VALUES
    ('FLASH-MOUSE', 16, TRUE), ('FLASH-HEADSET', 8, TRUE);

INSERT INTO products (sku_id, name, description, category, price_cents, display_order) VALUES
    ('FLASH-KEYBOARD', '机械键盘 K75', '75% 紧凑布局，适合日常办公和游戏。', '键盘', 19900, 1),
    ('FLASH-MOUSE', '无线鼠标 M2', '轻量外壳，双模连接，桌面更清爽。', '鼠标', 7900, 2),
    ('FLASH-HEADSET', '无线耳机 H1', '包耳式设计，专注工作或游戏都舒适。', '耳机', 12900, 3);

CREATE INDEX ix_orders_buyer_id ON orders (buyer_id, id);
