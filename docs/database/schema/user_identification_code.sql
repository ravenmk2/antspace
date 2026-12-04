-- Reading copy of 00001_platform.sql; execute embedded migrations instead.

CREATE TABLE `user_identification_code` (
    user_id BIGINT UNSIGNED NOT NULL,
    purpose VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    code_hash BINARY(32) NOT NULL,
    expires_at DATETIME(3) NOT NULL,
    PRIMARY KEY (user_id),
    UNIQUE KEY uq_user_identification_hash (code_hash)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
