-- Reading copy of 00016_jobs.sql; execute embedded migrations instead.

CREATE TABLE job_schedule_command (
 schedule_id BIGINT UNSIGNED NOT NULL,
 actor_user_id BIGINT UNSIGNED NOT NULL,
 request_key VARCHAR(128) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 payload_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 result_version BIGINT UNSIGNED NOT NULL,
 PRIMARY KEY(schedule_id,actor_user_id,request_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
