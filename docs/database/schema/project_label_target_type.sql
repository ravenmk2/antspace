-- Reading copy of 00003_collaboration.sql; execute embedded migrations instead.

CREATE TABLE `project_label_target_type` (
    label_id BIGINT UNSIGNED NOT NULL,
    object_type VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    PRIMARY KEY (label_id, object_type)
) ENGINE=InnoDB DEFAULT CHARACTER SET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
