package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

// TestMigrateDegradedStatus runs the migration on the state of an endpoint
// that's down, with one triggered alert and one that isn't.
func TestMigrateDegradedStatus(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	ep := d.Ent.Endpoint.Create().SetKey("api").SetName("API").SetType("http").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)
	fresh := d.Ent.Endpoint.Create().SetKey("new").SetName("New").SetType("http").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)
	for _, q := range []string{
		`DELETE FROM argus_schema_migrations WHERE name LIKE '%add_degraded_status.sql'`,
		`ALTER TABLE endpoint_states DROP COLUMN downtimes, ADD COLUMN changed_at timestamptz NOT NULL DEFAULT now()`,
		`ALTER TABLE region_states DROP COLUMN consecutive_unhealthy, DROP COLUMN consecutive_healthy`,
		`ALTER TABLE region_states RENAME COLUMN alert_statuses TO failing_alerts`,
	} {
		if _, err := d.SQL.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.SQL.ExecContext(ctx, `INSERT INTO region_states (endpoint_id, region, status, consecutive_failures, last_checked_at, failing_alerts)
		VALUES ($1, 'home', 'down', 4, now(), '[true, false]')`, ep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SQL.ExecContext(ctx, `INSERT INTO endpoint_states (endpoint_id, status, changed_at, last_checked_at, triggered_alerts)
		VALUES ($1, 'down', now() - interval '1 hour', now(), '[true, false]'), ($2, 'unknown', now(), NULL, NULL)`, ep.ID, fresh.ID); err != nil {
		t.Fatal(err)
	}

	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rs := ep.QueryRegionStates().OnlyX(ctx)
	if rs.ConsecutiveUnhealthy != 4 || rs.ConsecutiveHealthy != 0 {
		t.Errorf("%d unhealthy and %d healthy checks, want 4 and 0", rs.ConsecutiveUnhealthy, rs.ConsecutiveHealthy)
	}
	if got := rs.AlertStatuses; len(got) != 2 || got[0] != "down" || got[1] != "up" {
		t.Errorf("alert statuses = %q, want down and up", got)
	}
	if got := ep.QueryState().OnlyX(ctx).Downtimes; len(got) != 2 || got[0] != time.Hour || got[1] != time.Hour {
		t.Errorf("downtimes = %v, want an hour for both alerts", got)
	}
	if got := ep.QueryState().OnlyX(ctx).TriggeredAlerts; len(got) != 2 || got[0] != "down" || got[1] != "" {
		t.Errorf("triggered alerts = %q, want down and empty", got)
	}
	if got := fresh.QueryState().OnlyX(ctx).TriggeredAlerts; got != nil {
		t.Errorf("triggered alerts of an unchecked endpoint = %q, want none", got)
	}
}
