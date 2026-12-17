USE flashsale;

ALTER TABLE products
    ADD COLUMN listed BOOLEAN NOT NULL DEFAULT TRUE,
    ADD CONSTRAINT ck_products_listed CHECK (listed IN (0, 1));
