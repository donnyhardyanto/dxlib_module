IF SCHEMA_ID('general') IS NULL EXEC('CREATE SCHEMA [general]');
CREATE TABLE [general].[schema_migration] (
    [id] BIGINT IDENTITY(1,1) PRIMARY KEY,
    [uid] VARCHAR(255) DEFAULT CONCAT(CONVERT(VARCHAR(50), CAST(DATEDIFF_BIG(MICROSECOND, '1970-01-01', SYSUTCDATETIME()) AS VARBINARY(8)), 2), LOWER(REPLACE(CONVERT(VARCHAR(36), NEWID()), '-', ''))) NOT NULL UNIQUE,
    [part_nameid] VARCHAR(100) NOT NULL,
    [version] BIGINT NOT NULL,
    [name] VARCHAR(255) NOT NULL,
    [file_hash] VARCHAR(100) NOT NULL,
    [app_version] VARCHAR(50) NOT NULL,
    [status] VARCHAR(20) NOT NULL,
    [start_time] DATETIMEOFFSET NOT NULL,
    [end_time] DATETIMEOFFSET
);
CREATE UNIQUE NONCLUSTERED INDEX [schema_migration_part_version_uidx] ON [general].[schema_migration] ([part_nameid], [version]);
ALTER TABLE [general].[schema_migration] ADD CONSTRAINT [schema_migration_status_check] CHECK ([status] IN ('STARTED', 'SUCCEEDED', 'FAILED'));
