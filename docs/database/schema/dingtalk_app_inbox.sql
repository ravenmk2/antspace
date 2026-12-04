-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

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
    image_input_mode VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    status VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    session_mapping_id BIGINT UNSIGNED NULL,
    session_generation BIGINT UNSIGNED NULL,
    agent_input_id BIGINT UNSIGNED NULL,
    agent_session_id BIGINT UNSIGNED NULL,
    next_check_at DATETIME(3) NULL,
    error_code VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL,
    PRIMARY KEY (id),
    UNIQUE KEY uq_dingtalk_app_message (app_id,msg_id),
    UNIQUE KEY uq_app_input (agent_input_id), KEY idx_app_inbox_work (status,next_check_at,id),
    KEY idx_app_inbox_session (session_mapping_id,session_generation,status,id),
    KEY idx_app_inbox_app (app_id,id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
