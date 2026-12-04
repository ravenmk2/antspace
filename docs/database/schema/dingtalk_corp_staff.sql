-- Reading copy of 00018_dingtalk_apps.sql; execute embedded migrations instead.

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
