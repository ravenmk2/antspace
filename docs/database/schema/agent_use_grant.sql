-- Reading copy of 00012_agent_definitions.sql; execute embedded migrations instead.

CREATE TABLE agent_use_grant (
    agent_id BIGINT UNSIGNED NOT NULL,
    subject_kind VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    subject_id BIGINT UNSIGNED NOT NULL,
    granted_by_user_id BIGINT UNSIGNED NOT NULL,
    created_at DATETIME(3) NOT NULL,
    PRIMARY KEY (agent_id,subject_kind,subject_id),
    KEY idx_agent_use_subject (subject_kind,subject_id,agent_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
