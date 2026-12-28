-- Modify "endpoint_states" table
ALTER TABLE "endpoint_states" ADD COLUMN "downtimes" jsonb NULL;
UPDATE "endpoint_states" SET "downtimes" = (
  SELECT jsonb_agg("downtime") FROM (
    SELECT greatest(0, extract(epoch FROM "last_checked_at" - "changed_at") * 1000)::bigint * 1000000 AS "downtime"
    FROM jsonb_array_elements("triggered_alerts")
  ) AS "alerts"
) WHERE "status" = 'down' AND jsonb_typeof("triggered_alerts") = 'array';
ALTER TABLE "endpoint_states" DROP COLUMN "changed_at";
-- Modify "region_states" table
ALTER TABLE "region_states" ADD COLUMN "consecutive_unhealthy" bigint NOT NULL DEFAULT 0, ADD COLUMN "consecutive_healthy" bigint NOT NULL DEFAULT 0;
-- Until now a check either failed or was healthy
UPDATE "region_states" SET "consecutive_unhealthy" = "consecutive_failures", "consecutive_healthy" = "consecutive_successes";
-- Alerts keep a status instead of whether they failed
ALTER TABLE "region_states" RENAME COLUMN "failing_alerts" TO "alert_statuses";
UPDATE "region_states" SET "alert_statuses" = (
  SELECT coalesce(jsonb_agg(CASE WHEN a.value::boolean THEN 'down' ELSE 'up' END ORDER BY a.i), '[]')
  FROM jsonb_array_elements("alert_statuses") WITH ORDINALITY AS a(value, i)
) WHERE jsonb_typeof("alert_statuses") = 'array';
UPDATE "endpoint_states" SET "triggered_alerts" = (
  SELECT coalesce(jsonb_agg(CASE WHEN a.value::boolean THEN 'down' ELSE '' END ORDER BY a.i), '[]')
  FROM jsonb_array_elements("triggered_alerts") WITH ORDINALITY AS a(value, i)
) WHERE jsonb_typeof("triggered_alerts") = 'array';
