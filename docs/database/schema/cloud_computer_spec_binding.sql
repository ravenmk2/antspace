-- Reading copy of 00013_cloud_computers.sql; execute embedded migrations instead.

CREATE TABLE `cloud_computer_spec_binding` (
    `id` BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    `agent_id` BIGINT UNSIGNED NULL,
    `cloud_computer_mode` VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    `pool_capacity` SMALLINT UNSIGNED NULL,
    `spec_id` BIGINT UNSIGNED NULL,
    `row_version` BIGINT UNSIGNED NOT NULL,
    `updated_by_user_id` BIGINT UNSIGNED NULL,
    `created_at` DATETIME(3) NOT NULL,
    `updated_at` DATETIME(3) NOT NULL,
    `owner_key` BIGINT UNSIGNED GENERATED ALWAYS AS (COALESCE(agent_id,0)) STORED,
    PRIMARY KEY (id),
    CONSTRAINT ck_cloud_binding_mode CHECK (
        (agent_id IS NULL AND cloud_computer_mode='personal' AND pool_capacity IS NULL)
        OR (agent_id IS NOT NULL AND cloud_computer_mode='user_dedicated' AND pool_capacity IS NULL)
        OR (agent_id IS NOT NULL AND cloud_computer_mode='shared_pool' AND pool_capacity IS NOT NULL AND pool_capacity BETWEEN 1 AND 100)
    ),
    UNIQUE KEY uq_cloud_spec_binding_owner (owner_key),
    KEY idx_cloud_binding_spec (spec_id,owner_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
