package db_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

// migrateFrom runs seed on the schema from before the migration in the file
// name, then applies that migration and all later ones. seed is plain SQL, since
// the ent client only fits the latest schema.
func migrateFrom(t *testing.T, name string, seed ...string) *db.DB {
	t.Helper()
	d := testdb.NewEmpty(t)
	ctx := context.Background()
	if err := d.MigrateBefore(ctx, name); err != nil {
		t.Fatal(err)
	}
	for _, q := range seed {
		if _, err := d.SQL.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

// TestMigrateDegradedStatus runs the migration on the state of an endpoint
// that's down, with one triggered alert and one that isn't.
func TestMigrateDegradedStatus(t *testing.T) {
	d := migrateFrom(t, "20261228204956_add_degraded_status.sql",
		`INSERT INTO endpoints (id, key, name, type, interval_seconds, spec, updated_at) VALUES
			(1, 'api', 'API', 'http', 60, '{}', now()),
			(2, 'new', 'New', 'http', 60, '{}', now())`,
		`INSERT INTO region_states (endpoint_id, region, status, consecutive_failures, last_checked_at, failing_alerts)
			VALUES (1, 'home', 'down', 4, now(), '[true, false]')`,
		`INSERT INTO endpoint_states (endpoint_id, status, changed_at, last_checked_at, triggered_alerts)
			VALUES (1, 'down', now() - interval '1 hour', now(), '[true, false]'), (2, 'unknown', now(), NULL, NULL)`,
	)
	ctx := context.Background()
	ep, fresh := d.Ent.Endpoint.GetX(ctx, 1), d.Ent.Endpoint.GetX(ctx, 2)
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

// TestMigrateAlertTargets runs the migration on the states of an endpoint with
// two alerts and of one without alerts.
func TestMigrateAlertTargets(t *testing.T) {
	d := migrateFrom(t, "20261228223004_add_alert_state_targets.sql",
		`INSERT INTO endpoints (id, key, name, type, interval_seconds, spec, updated_at) VALUES
			(1, 'api', 'API', 'http', 60, '{"alerts":[{"target":"slack"},{"target":"acme/email"}]}', now()),
			(2, 'web', 'Web', 'http', 60, '{}', now())`,
		`INSERT INTO endpoint_states (endpoint_id, status) VALUES (1, 'down'), (2, 'up')`,
		`INSERT INTO region_states (endpoint_id, region, last_checked_at) VALUES (1, 'home', now()), (2, 'home', now())`,
	)
	ctx := context.Background()
	for id, want := range map[int][]string{1: {"slack", "acme/email"}, 2: {}} {
		ep := d.Ent.Endpoint.GetX(ctx, id)
		if got := ep.QueryState().OnlyX(ctx).AlertTargets; !slices.Equal(got, want) {
			t.Errorf("%s: endpoint state has targets %q, want %q", ep.Key, got, want)
		}
		if got := ep.QueryRegionStates().OnlyX(ctx).AlertTargets; !slices.Equal(got, want) {
			t.Errorf("%s: region state has targets %q, want %q", ep.Key, got, want)
		}
	}
}
