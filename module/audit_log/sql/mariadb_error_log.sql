CREATE TABLE `audit_log.error_log` (
    `id` BIGINT AUTO_INCREMENT PRIMARY KEY,
    `uid` VARCHAR(255) DEFAULT CONCAT(HEX(FLOOR(UNIX_TIMESTAMP(NOW(6)) * 1000000)), REPLACE(UUID(), '-', '')) NOT NULL UNIQUE,
    `at` VARCHAR(35) NOT NULL,
    `prefix` VARCHAR(255) NOT NULL,
    `log_level` VARCHAR(20) NOT NULL,
    `location` VARCHAR(1024) NOT NULL,
    `url` VARCHAR(2048),
    `message` TEXT NOT NULL,
    `stack` TEXT,
    `created_at` VARCHAR(35) DEFAULT DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%f000Z') NOT NULL
);
CREATE VIEW `audit_log.v_error_log` AS SELECT `id`, `uid`, `at`, `prefix`, `log_level`, `location`, `url`, `message`, `stack`, `created_at` FROM `audit_log.error_log`;
