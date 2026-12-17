USE flashsale;

CREATE TABLE accounts (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT PRIMARY KEY,
    username VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    role ENUM('user', 'merchant') NOT NULL,
    store_name VARCHAR(40) NOT NULL DEFAULT '',
    password_hash BINARY(48) NOT NULL,
    UNIQUE KEY uq_accounts_username (username),
    CHECK ((role = 'user' AND store_name = '') OR (role = 'merchant' AND CHAR_LENGTH(store_name) >= 2))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE account_sessions (
    token_hash BINARY(32) NOT NULL PRIMARY KEY,
    account_id BIGINT UNSIGNED NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    INDEX ix_account_sessions_expiry (expires_at),
    FOREIGN KEY (account_id) REFERENCES accounts (id) ON DELETE CASCADE
) ENGINE=InnoDB;
