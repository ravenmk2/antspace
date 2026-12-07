-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

CREATE TABLE `dingtalk_app_bot` (
    app_id BIGINT UNSIGNED NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT FALSE,
    robot_code VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    agent_id BIGINT UNSIGNED NULL,
    binding_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    direct_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    row_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    reply_mode VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'final_only',
    image_input_mode VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'workspace_upload',
    followup_timeout_minutes INT UNSIGNED NULL DEFAULT 30,
    lease_token VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    lease_until DATETIME(3) NULL,
    connection_status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'offline',
    last_connected_at DATETIME(3) NULL,
    last_error_code VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    PRIMARY KEY (app_id), KEY idx_app_bot_agent (agent_id), KEY idx_app_bot_lease (enabled,lease_until)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
