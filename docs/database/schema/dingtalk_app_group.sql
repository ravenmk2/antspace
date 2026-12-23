-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

CREATE TABLE `dingtalk_app_group` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    app_id BIGINT UNSIGNED NOT NULL,
    conversation_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    display_name VARCHAR(255) NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    agent_id BIGINT UNSIGNED NULL,
    session_mode VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'per_user',
    reply_mode VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'final_only',
    image_input_mode VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'workspace_upload',
    followup_timeout_minutes INT UNSIGNED NULL DEFAULT 30,
    route_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    row_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    first_seen_at DATETIME(3) NOT NULL,
    last_seen_at DATETIME(3) NOT NULL,
    decided_by_user_id BIGINT UNSIGNED NULL,
    decided_at DATETIME(3) NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_dingtalk_app_group (app_id,conversation_id),
    KEY idx_app_group_seen (app_id,last_seen_at)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
