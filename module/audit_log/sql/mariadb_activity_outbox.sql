CREATE TABLE `audit_log.user_activity_log_outbox` (
    `id` BIGINT AUTO_INCREMENT PRIMARY KEY,
    `uid` VARCHAR(255) DEFAULT CONCAT(HEX(FLOOR(UNIX_TIMESTAMP(NOW(6)) * 1000000)), REPLACE(UUID(), '-', '')) NOT NULL UNIQUE,
    `app_nameid` VARCHAR(100) NOT NULL,
    `sent_number` BIGINT NOT NULL,
    `previous_activity_uid` VARCHAR(255) UNIQUE,
    `activity_name` VARCHAR(100) NOT NULL,
    `activity_result_status` VARCHAR(20) NOT NULL,
    `error_message` TEXT,
    `start_time` VARCHAR(35) NOT NULL,
    `end_time` VARCHAR(35),
    `actor_kind` VARCHAR(30) NOT NULL,
    `user_id` VARCHAR(255),
    `user_uid` VARCHAR(255),
    `user_loginid` VARCHAR(255),
    `user_fullname` VARCHAR(255),
    `api_url` VARCHAR(1024),
    `api_title` VARCHAR(255),
    `method` VARCHAR(20),
    `status_code` INT,
    `request_uid` VARCHAR(255),
    `ip_address` VARCHAR(50),
    `ip_address_web_app` VARCHAR(50),
    `organization_uid` VARCHAR(255),
    `record_kind` VARCHAR(100),
    `record_uid` VARCHAR(255),
    `record_name` VARCHAR(255),
    `changed_fields` JSON,
    `created_at` VARCHAR(35) DEFAULT DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%f000Z') NOT NULL
);
CREATE UNIQUE INDEX `user_activity_log_outbox_sent_number_uidx` ON `audit_log.user_activity_log_outbox` (`app_nameid`, `sent_number`);
ALTER TABLE `audit_log.user_activity_log_outbox` ADD CONSTRAINT `user_activity_log_outbox_activity_result_status_check` CHECK (`activity_result_status` IN ('STARTED', 'SUCCEEDED', 'REFUSED', 'FAILED', 'CANCELLED', 'EXPIRED'));
CREATE TABLE `audit_log.user_activity_log_outbox_counter` (
    `id` BIGINT AUTO_INCREMENT PRIMARY KEY,
    `app_nameid` VARCHAR(100) NOT NULL UNIQUE,
    `last_number` BIGINT NOT NULL
);
