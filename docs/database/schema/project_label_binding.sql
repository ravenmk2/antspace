-- Reading copy of 00003_collaboration.sql; execute embedded migrations instead.

CREATE TABLE `project_label_binding` (
    project_id BIGINT UNSIGNED NOT NULL,
    object_type VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    object_id BIGINT UNSIGNED NOT NULL,
    label_id BIGINT UNSIGNED NOT NULL,
    created_at DATETIME(3) NOT NULL,
    PRIMARY KEY (project_id, object_type, object_id, label_id),
    KEY idx_project_label_binding_label (project_id, label_id, object_type, object_id)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
