-- Modify "results" table
ALTER TABLE "results" ADD COLUMN "quorum" bigint NOT NULL DEFAULT 1;
-- Copy the rollups to the endpoint as a whole. Only the home region has any so far, so both count the same
INSERT INTO "rollups" ("endpoint_id", "region", "resolution", "bucket", "checks", "successes", "maintenance", "rt_sum_ms", "rt_min_ms", "rt_max_ms")
SELECT "endpoint_id", '', "resolution", "bucket", "checks", "successes", "maintenance", "rt_sum_ms", "rt_min_ms", "rt_max_ms"
FROM "rollups" WHERE "region" = 'home';
