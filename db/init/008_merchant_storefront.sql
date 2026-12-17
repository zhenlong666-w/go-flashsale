USE flashsale;

-- NULL denotes the original platform fixtures. Their owner and data do not change.
ALTER TABLE products
    ADD COLUMN merchant_id BIGINT UNSIGNED NULL,
    ADD FOREIGN KEY (merchant_id) REFERENCES accounts (id);
CREATE INDEX ix_campaigns_sku_ends ON campaigns (sku_id, ends_at);
CREATE INDEX ix_orders_campaign_id ON orders (campaign_id, id);
