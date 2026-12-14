-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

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
