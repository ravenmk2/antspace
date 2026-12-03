-- Reading copy of 00003_collaboration.sql; execute embedded migrations instead.

CREATE TABLE `activity` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    scope_kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    scope_id BIGINT UNSIGNED NOT NULL,
    source_kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    source_id BIGINT UNSIGNED NOT NULL,
    title VARCHAR(200) NOT NULL,
    details TEXT NULL,
    icon_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    level TINYINT UNSIGNED NOT NULL DEFAULT 20,
    target VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NULL,
    idempotency_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NULL,
    created_at DATETIME(3) NOT NULL,
    PRIMARY KEY (id),
    KEY idx_activity_scope_feed (scope_kind, scope_id, id),
    UNIQUE KEY uq_activity_publish (source_kind, source_id, scope_kind, scope_id, idempotency_key)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
