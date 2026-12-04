-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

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
