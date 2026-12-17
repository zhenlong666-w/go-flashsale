USE flashsale;

CREATE TABLE order_requests (
    buyer_id BIGINT UNSIGNED NOT NULL,
    request_key VARBINARY(128) NOT NULL,
    request_hash BINARY(32) NOT NULL,
    order_id BIGINT UNSIGNED NULL,
    PRIMARY KEY (buyer_id, request_key),
    FOREIGN KEY (order_id) REFERENCES orders (id)
) ENGINE=InnoDB;
