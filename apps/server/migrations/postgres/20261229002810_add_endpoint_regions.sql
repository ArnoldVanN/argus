-- Modify "endpoints" table
ALTER TABLE "endpoints" ADD COLUMN "regions" jsonb NOT NULL DEFAULT '["home"]';
