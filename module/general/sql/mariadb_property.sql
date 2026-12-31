CREATE TABLE `general.property` (
    `id` BIGINT AUTO_INCREMENT PRIMARY KEY,
    `uid` VARCHAR(255) DEFAULT CONCAT(HEX(FLOOR(UNIX_TIMESTAMP(NOW(6)) * 1000000)), REPLACE(UUID(), '-', '')) NOT NULL UNIQUE,
    `nameid` VARCHAR(255) NOT NULL UNIQUE,
    `type` VARCHAR(30) NOT NULL,
    `value` JSON NOT NULL,
    `is_deleted` BOOLEAN DEFAULT false NOT NULL,
    `created_at` VARCHAR(35) DEFAULT DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%f000Z') NOT NULL,
    `created_by_user_id` VARCHAR(255),
    `created_by_user_nameid` VARCHAR(255),
    `last_modified_at` VARCHAR(35) DEFAULT DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%f000Z') NOT NULL,
    `last_modified_by_user_id` VARCHAR(255),
    `last_modified_by_user_nameid` VARCHAR(255)
);
