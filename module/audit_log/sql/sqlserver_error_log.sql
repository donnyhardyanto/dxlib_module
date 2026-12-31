IF SCHEMA_ID('audit_log') IS NULL EXEC('CREATE SCHEMA [audit_log]');
CREATE TABLE [audit_log].[error_log] (
    [id] BIGINT IDENTITY(1,1) PRIMARY KEY,
    [uid] VARCHAR(255) DEFAULT CONCAT(CONVERT(VARCHAR(50), CAST(DATEDIFF_BIG(MICROSECOND, '1970-01-01', SYSUTCDATETIME()) AS VARBINARY(8)), 2), LOWER(REPLACE(CONVERT(VARCHAR(36), NEWID()), '-', ''))) NOT NULL UNIQUE,
    [at] DATETIMEOFFSET NOT NULL,
    [prefix] VARCHAR(255) NOT NULL,
    [log_level] VARCHAR(20) NOT NULL,
    [location] VARCHAR(1024) NOT NULL,
    [url] VARCHAR(2048),
    [message] VARCHAR(MAX) NOT NULL,
    [stack] VARCHAR(MAX),
    [created_at] DATETIMEOFFSET DEFAULT SYSDATETIMEOFFSET() NOT NULL
);
CREATE VIEW [audit_log].[v_error_log] AS SELECT [id], [uid], [at], [prefix], [log_level], [location], [url], [message], [stack], [created_at] FROM [audit_log].[error_log];
