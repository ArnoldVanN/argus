-- Modify "incidents" table
ALTER TABLE "incidents" ADD COLUMN "request_id" character varying NULL;
-- Create index "incident_site_request_id" to table: "incidents"
CREATE UNIQUE INDEX "incident_site_request_id" ON "incidents" ("site", "request_id");
-- Modify "status_updates" table
ALTER TABLE "status_updates" ADD COLUMN "request_id" character varying NULL;
