CREATE SCHEMA IF NOT EXISTS "audit_log";
CREATE TABLE "audit_log"."error_log" (
    "id" BIGSERIAL PRIMARY KEY,
    "uid" VARCHAR(255) DEFAULT CONCAT(to_hex((extract(epoch from now()) * 1000000)::bigint), gen_random_uuid()::text) NOT NULL UNIQUE,
    "at" TIMESTAMP WITH TIME ZONE NOT NULL,
    "prefix" VARCHAR(255) NOT NULL,
    "log_level" VARCHAR(20) NOT NULL,
    "location" VARCHAR(1024) NOT NULL,
    "url" VARCHAR(2048),
    "message" VARCHAR(32768) NOT NULL,
    "stack" VARCHAR(32768),
    "created_at" TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP NOT NULL
);
CREATE VIEW "audit_log"."v_error_log" AS SELECT "id", "uid", "at", "prefix", "log_level", "location", "url", "message", "stack", "created_at" FROM "audit_log"."error_log";
