IF SCHEMA_ID('audit_log') IS NULL EXEC('CREATE SCHEMA [audit_log]');
CREATE TABLE [audit_log].[user_activity_log] (
    [id] BIGINT PRIMARY KEY,
    [uid] VARCHAR(255) NOT NULL UNIQUE,
    [app_nameid] VARCHAR(100) NOT NULL,
    [sent_number] BIGINT,
    [previous_activity_id] BIGINT,
    [recorder_note] VARCHAR(1024),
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
    [created_at] DATETIMEOFFSET NOT NULL,
    [recorded_at] DATETIMEOFFSET NOT NULL,
    [seal_key_version] INT NOT NULL,
    [activity_seal] VARCHAR(100) NOT NULL
);
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_previous_activity_id_uidx] ON [audit_log].[user_activity_log] ([previous_activity_id]) WHERE [previous_activity_id] IS NOT NULL;
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_sent_number_uidx] ON [audit_log].[user_activity_log] ([app_nameid], [sent_number]) WHERE [sent_number] IS NOT NULL;
CREATE NONCLUSTERED INDEX [user_activity_log_organization_uid_idx] ON [audit_log].[user_activity_log] ([organization_uid], [id]);
CREATE NONCLUSTERED INDEX [user_activity_log_user_uid_idx] ON [audit_log].[user_activity_log] ([user_uid], [id]);
CREATE NONCLUSTERED INDEX [user_activity_log_record_uid_idx] ON [audit_log].[user_activity_log] ([record_uid], [id]);
ALTER TABLE [audit_log].[user_activity_log] ADD CONSTRAINT [user_activity_log_activity_result_status_check] CHECK ([activity_result_status] IN ('STARTED', 'SUCCEEDED', 'REFUSED', 'FAILED', 'CANCELLED', 'EXPIRED'));
CREATE TABLE [audit_log].[user_activity_log_archive] (
    [id] BIGINT PRIMARY KEY,
    [uid] VARCHAR(255) NOT NULL UNIQUE,
    [app_nameid] VARCHAR(100) NOT NULL,
    [sent_number] BIGINT,
    [previous_activity_id] BIGINT,
    [recorder_note] VARCHAR(1024),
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
    [created_at] DATETIMEOFFSET NOT NULL,
    [recorded_at] DATETIMEOFFSET NOT NULL,
    [seal_key_version] INT NOT NULL,
    [activity_seal] VARCHAR(100) NOT NULL
);
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_archive_previous_activity_id_uidx] ON [audit_log].[user_activity_log_archive] ([previous_activity_id]) WHERE [previous_activity_id] IS NOT NULL;
CREATE UNIQUE NONCLUSTERED INDEX [user_activity_log_archive_sent_number_uidx] ON [audit_log].[user_activity_log_archive] ([app_nameid], [sent_number]) WHERE [sent_number] IS NOT NULL;
CREATE NONCLUSTERED INDEX [user_activity_log_archive_organization_uid_idx] ON [audit_log].[user_activity_log_archive] ([organization_uid], [id]);
CREATE NONCLUSTERED INDEX [user_activity_log_archive_user_uid_idx] ON [audit_log].[user_activity_log_archive] ([user_uid], [id]);
CREATE NONCLUSTERED INDEX [user_activity_log_archive_record_uid_idx] ON [audit_log].[user_activity_log_archive] ([record_uid], [id]);
ALTER TABLE [audit_log].[user_activity_log_archive] ADD CONSTRAINT [user_activity_log_archive_activity_result_status_check] CHECK ([activity_result_status] IN ('STARTED', 'SUCCEEDED', 'REFUSED', 'FAILED', 'CANCELLED', 'EXPIRED'));
CREATE VIEW [audit_log].[v_user_activity_log] AS SELECT [id], [uid], [app_nameid], [sent_number], [previous_activity_id], [recorder_note], [activity_name], [activity_result_status], [error_message], [start_time], [end_time], [actor_kind], [user_id], [user_uid], [user_loginid], [user_fullname], [api_url], [api_title], [method], [status_code], [request_uid], [ip_address], [ip_address_web_app], [organization_uid], [record_kind], [record_uid], [record_name], [changed_fields], [created_at], [recorded_at], [seal_key_version], [activity_seal] FROM [audit_log].[user_activity_log];
