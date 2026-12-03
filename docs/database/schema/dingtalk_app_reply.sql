-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

CREATE TABLE `dingtalk_app_reply` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    inbox_id BIGINT UNSIGNED NOT NULL,
    part_no INT UNSIGNED NOT NULL,
    reply_kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    agent_event_id BIGINT UNSIGNED NULL,
    body_text TEXT NOT NULL,
    status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    attempt_count INT UNSIGNED NOT NULL DEFAULT 0,
    next_attempt_at DATETIME(3) NULL,
    lease_token VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    lease_until DATETIME(3) NULL,
    provider_receipt VARCHAR(512) NULL,
    error_code VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    accepted_at DATETIME(3) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_app_reply_part (inbox_id,part_no), KEY idx_app_reply_queue (status,next_attempt_at,id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
