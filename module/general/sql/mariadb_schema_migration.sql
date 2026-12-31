CREATE TABLE `general.schema_migration` (
    `id` BIGINT AUTO_INCREMENT PRIMARY KEY,
    `uid` VARCHAR(255) DEFAULT CONCAT(HEX(FLOOR(UNIX_TIMESTAMP(NOW(6)) * 1000000)), REPLACE(UUID(), '-', '')) NOT NULL UNIQUE,
    `part_nameid` VARCHAR(100) NOT NULL,
    `version` BIGINT NOT NULL,
    `name` VARCHAR(255) NOT NULL,
    `file_hash` VARCHAR(100) NOT NULL,
    `app_version` VARCHAR(50) NOT NULL,
    `status` VARCHAR(20) NOT NULL,
    `start_time` VARCHAR(35) NOT NULL,
    `end_time` VARCHAR(35)
);
CREATE UNIQUE INDEX `schema_migration_part_version_uidx` ON `general.schema_migration` (`part_nameid`, `version`);
ALTER TABLE `general.schema_migration` ADD CONSTRAINT `schema_migration_status_check` CHECK (`status` IN ('STARTED', 'SUCCEEDED', 'FAILED'));
