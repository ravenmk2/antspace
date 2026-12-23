-- +goose NO TRANSACTION
-- +goose Up

CREATE TABLE `dingtalk_corp_staff` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    corp_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    staff_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    user_id BIGINT UNSIGNED NOT NULL,
    bound_at DATETIME(3) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_corp_staff (corp_id,staff_id),
    UNIQUE KEY uq_user_corp (user_id,corp_id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE `dingtalk_app` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    scope_kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    scope_id BIGINT UNSIGNED NOT NULL,
    name VARCHAR(100) NOT NULL,
    corp_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    client_id VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    secret_ciphertext TEXT NULL,
    secret_key_version VARCHAR(16) NULL,
    credentials_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    row_version BIGINT UNSIGNED NOT NULL DEFAULT 1,
    created_at DATETIME(3) NOT NULL,
    updated_at DATETIME(3) NOT NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_dingtalk_app_client (client_id),
    UNIQUE KEY uq_dingtalk_app_name (scope_kind,scope_id,name)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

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

CREATE TABLE `dingtalk_app_session` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    app_id BIGINT UNSIGNED NOT NULL,
    binding_version BIGINT UNSIGNED NOT NULL,
    chat_type VARCHAR(8) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    conversation_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    sender_staff_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    route_version BIGINT UNSIGNED NOT NULL,
    staff_binding_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
    session_generation BIGINT UNSIGNED NOT NULL DEFAULT 1,
    idle_since_at DATETIME(3) NULL,
    agent_session_id BIGINT UNSIGNED NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_app_session_route (app_id,binding_version,chat_type,conversation_id,sender_staff_id,route_version,staff_binding_id),
    UNIQUE KEY uq_app_session_agent (agent_session_id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE `dingtalk_app_inbox` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    app_id BIGINT UNSIGNED NOT NULL,
    msg_id VARCHAR(320) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    chat_type VARCHAR(8) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    conversation_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    sender_staff_id VARCHAR(256) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    received_at DATETIME(3) NOT NULL,
    binding_version BIGINT UNSIGNED NOT NULL,
    route_version BIGINT UNSIGNED NOT NULL,
    agent_id BIGINT UNSIGNED NULL,
    body_text MEDIUMTEXT NULL,
    command_name VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    reply_mode VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT 'final_only',
    image_input_mode VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    session_mapping_id BIGINT UNSIGNED NULL,
    session_generation BIGINT UNSIGNED NULL,
    last_scanned_seq BIGINT UNSIGNED NOT NULL DEFAULT 0,
    agent_input_id BIGINT UNSIGNED NULL,
    agent_session_id BIGINT UNSIGNED NULL,
    next_check_at DATETIME(3) NULL,
    error_code VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    message_context JSON NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_dingtalk_app_message (app_id,msg_id),
    UNIQUE KEY uq_app_input (agent_input_id), KEY idx_app_inbox_work (status,next_check_at,id),
    KEY idx_app_inbox_session (session_mapping_id,session_generation,status,id),
    KEY idx_app_inbox_app (app_id,id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE `dingtalk_app_inbox_attachment` (
    id BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    inbox_id BIGINT UNSIGNED NOT NULL,
    ordinal INT UNSIGNED NOT NULL,
    download_code_ciphertext TEXT NULL,
    status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    agent_attachment_id BIGINT UNSIGNED NULL,
    workspace_operation_id BIGINT UNSIGNED NULL,
    error_code VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    attachment_meta JSON NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_app_inbox_part (inbox_id,ordinal)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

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

-- +goose Down
SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'Restore matching database and data backups to downgrade';
