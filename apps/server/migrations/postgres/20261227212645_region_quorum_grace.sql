-- Modify "endpoint_states" table
ALTER TABLE "endpoint_states" DROP COLUMN "version", ADD COLUMN "awaited_regions" jsonb NULL;
