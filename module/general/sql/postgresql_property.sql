CREATE SCHEMA IF NOT EXISTS "general";
CREATE TABLE "general"."property" (
    "id" BIGSERIAL PRIMARY KEY,
    "uid" VARCHAR(255) DEFAULT CONCAT(to_hex((extract(epoch from now()) * 1000000)::bigint), gen_random_uuid()::text) NOT NULL UNIQUE,
    "nameid" VARCHAR(255) NOT NULL UNIQUE,
    "type" VARCHAR(30) NOT NULL,
    "value" JSONB NOT NULL,
    "is_deleted" BOOLEAN DEFAULT false NOT NULL,
    "created_at" TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP NOT NULL,
    "created_by_user_id" VARCHAR(255),
    "created_by_user_nameid" VARCHAR(255),
    "last_modified_at" TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP NOT NULL,
    "last_modified_by_user_id" VARCHAR(255),
    "last_modified_by_user_nameid" VARCHAR(255)
);
