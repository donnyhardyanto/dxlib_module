IF SCHEMA_ID('audit_log') IS NULL EXEC('CREATE SCHEMA [audit_log]');
CREATE TABLE [audit_log].[user_activity_log_outbox] (
    [id] BIGINT IDENTITY(1,1) PRIMARY KEY,
    [uid] VARCHAR(255) DEFAULT CONCAT(CONVERT(VARCHAR(50), CAST(DATEDIFF_BIG(MICROSECOND, '1970-01-01', SYSUTCDATETIME()) AS VARBINARY(8)), 2), LOWER(REPLACE(CONVERT(VARCHAR(36), NEWID()), '-', ''))) NOT NULL UNIQUE,
    [app_nameid] VARCHAR(100) NOT NULL,
    [sent_number] BIGINT NOT NULL,
    [previous_activity_uid] VARCHAR(255),
    [activity_name] VARCHAR(100) NOT NULL,
    [activity_result_status] VARCHAR(20) NOT NULL,
    [error_message] VARCHAR(MAX),
    [start_time] DATETIMEOFFSET NOT NULL,
    [end_time] DATETIMEOFFSET,
    [actor_kind] VARCHAR(30) NOT NULL,
    [user_id] VARCHAR(255),
    [user_uid] VARCHAR(255),
    [user_loginid] VARCHAR(255),
    [user_fullname] VARCHAR(255),
    [api_url] VARCHAR(1024),
    [api_title] VARCHAR(255),
    [method] VARCHAR(20),
    [status_code] INT,
    [request_uid] VARCHAR(255),
    [ip_address] VARCHAR(50),
    [ip_address_web_app] VARCHAR(50),
    [organization_uid] VARCHAR(255),
    [record_kind] VARCHAR(100),
    [record_uid] VARCHAR(255),
    [record_name] VARCHAR(255),
    [changed_fields] NVARCHAR(MAX),
    [created_at] DATETIMEOFFSET DEFAULT SYSDATETIMEOFFSET() NOT NULL
);
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_outbox_previous_activity_uid_uidx] ON [audit_log].[user_activity_log_outbox] ([previous_activity_uid]) WHERE [previous_activity_uid] IS NOT NULL;
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_outbox_sent_number_uidx] ON [audit_log].[user_activity_log_outbox] ([app_nameid], [sent_number]);
ALTER TABLE [audit_log].[user_activity_log_outbox] ADD CONSTRAINT [user_activity_log_outbox_activity_result_status_check] CHECK ([activity_result_status] IN ('STARTED', 'SUCCEEDED', 'REFUSED', 'FAILED', 'CANCELLED', 'EXPIRED'));
CREATE TABLE [audit_log].[user_activity_log_outbox_counter] (
    [id] BIGINT IDENTITY(1,1) PRIMARY KEY,
    [app_nameid] VARCHAR(100) NOT NULL UNIQUE,
    [last_number] BIGINT NOT NULL
);
