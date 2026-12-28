-- Modify "endpoint_states" table
ALTER TABLE "endpoint_states" ADD COLUMN "alert_targets" jsonb NULL;
-- Modify "region_states" table
ALTER TABLE "region_states" ADD COLUMN "alert_targets" jsonb NULL;
-- State saved until now is in the order of the endpoint's alerts
UPDATE "endpoint_states" SET "alert_targets" = "endpoints"."targets" FROM (
  SELECT "id", jsonb_path_query_array(convert_from("spec", 'UTF8')::jsonb, '$.alerts[*].target') AS "targets" FROM "endpoints"
) AS "endpoints" WHERE "endpoints"."id" = "endpoint_id";
UPDATE "region_states" SET "alert_targets" = "endpoint_states"."alert_targets"
FROM "endpoint_states" WHERE "endpoint_states"."endpoint_id" = "region_states"."endpoint_id";
