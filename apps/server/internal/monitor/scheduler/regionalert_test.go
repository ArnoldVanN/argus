package scheduler

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent/notification"
	"github.com/ArnoldVanN/argus/apps/server/ent/region"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	entworker "github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

func TestRegionAlert(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	d.Ent.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	d.Ent.Region.Create().SetKey("new").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	store := regions.New(d, []config.Region{{Key: "us", AlertTargets: []string{"ops", "pager", "ops"}}})
	start := time.Now().Truncate(time.Second)
	// Two replicas, which must send every alert once.
	watches := []silenceWatch{{db: d, regions: store, started: start}, {db: d, regions: store, started: start}}

	var lastSeen time.Time
	connect := func(region string, at time.Duration) {
		lastSeen = start.Add(at)
		d.Ent.Worker.Create().SetID(region + "/a").SetRegion(region).SetHostname("host").
			SetStartedAt(start).SetLastHeartbeat(lastSeen).
			OnConflictColumns(entworker.FieldID).UpdateLastHeartbeat().ExecX(ctx)
	}
	// check runs the watches at the given time and returns what they queued.
	check := func(at time.Duration) string {
		t.Helper()
		for i := range watches {
			if err := watches[i].checkRegions(ctx, start.Add(at)); err != nil {
				t.Fatal(err)
			}
		}
		var sent []string
		for _, n := range d.Ent.Notification.Query().Order(notification.ByID()).AllX(ctx) {
			var ev notify.Event
			if err := json.Unmarshal(n.Event, &ev); err != nil {
				t.Fatal(err)
			}
			if n.Region == nil || *n.Region != ev.Region || n.Target != ev.Target {
				t.Errorf("event %s is queued for region %v and target %s", n.Event, n.Region, n.Target)
			}
			sent = append(sent, ev.Region+" "+string(ev.Kind)+" "+ev.Target)
			if ev.Kind == notify.Resolved && ev.DowntimeMs != (3*time.Minute).Milliseconds() {
				t.Errorf("%s was gone for %dms, want 3 minutes", ev.Region, ev.DowntimeMs)
			}
			want := "no agent has been connected since " + lastSeen.UTC().Format(time.RFC3339) + ", so argus receives no results from this region"
			if ev.Kind == notify.Triggered && ev.Error != want {
				t.Errorf("%s is down with error %q, want %q", ev.Region, ev.Error, want)
			}
		}
		d.Ent.Notification.Delete().ExecX(ctx)
		slices.Sort(sent)
		return strings.Join(sent, ", ")
	}
	expect := func(at time.Duration, want string) {
		t.Helper()
		if got := check(at); got != want {
			t.Errorf("after %s: sent %q, want %q", at, got, want)
		}
	}

	expect(0, "")
	expect(time.Hour, "") // no agent has connected yet

	connect("eu", time.Hour)
	connect("us", time.Hour)
	expect(time.Hour, "")
	expect(time.Hour+regionLostAfter-time.Second, "")
	expect(time.Hour+regionLostAfter, "eu triggered ops, us triggered ops, us triggered pager")
	expect(time.Hour+regionLostAfter+30*time.Second, "")

	d.Ent.Region.Update().Where(region.Key("eu")).SetAlertTargets([]string{"pager"}).ExecX(ctx)
	expect(time.Hour+regionLostAfter+45*time.Second, "eu triggered pager")

	connect("eu", time.Hour+3*time.Minute)
	connect("us", time.Hour+3*time.Minute)
	expect(time.Hour+3*time.Minute, "eu resolved pager, us resolved ops, us resolved pager")
	expect(time.Hour+4*time.Minute, "")

	// Agents need time to connect to an argus that was down.
	for i := range watches {
		watches[i].started = start.Add(5 * time.Hour)
	}
	expect(5*time.Hour+time.Minute, "")
	expect(5*time.Hour+regionLostAfter, "eu triggered pager, us triggered ops, us triggered pager")

	d.Ent.Region.Update().Where(region.Key("eu")).SetAlertTargets([]string{"ops"}).ExecX(ctx)
	connect("eu", 5*time.Hour+3*time.Minute)
	expect(5*time.Hour+3*time.Minute, "") // ops wasn't alerted, and pager was removed

	d.Ent.Region.Delete().Where(region.Key("eu")).ExecX(ctx)
	expect(6*time.Hour, "")
	d.Ent.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	expect(7*time.Hour, "")
}

// TestRegionAlertAfterOutage has argus lose its database for longer than a
// region can be without agents.
func TestRegionAlertAfterOutage(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	unreachable, cancel := context.WithCancel(ctx)
	cancel()
	d.Ent.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	start := time.Now().Truncate(time.Second)
	d.Ent.Worker.Create().SetID("eu/a").SetRegion("eu").SetHostname("host").SetStartedAt(start).SetLastHeartbeat(start).ExecX(ctx)
	w := silenceWatch{db: d, regions: regions.New(d, nil), started: start, lastRun: start}

	w.run(ctx, start)
	const outage = regionLostAfter + time.Minute
	for at := silenceInterval; at < outage; at += silenceInterval {
		w.run(unreachable, start.Add(at))
	}
	for at := outage; at < outage+regionLostAfter; at += silenceInterval {
		w.run(ctx, start.Add(at))
		if d.Ent.Notification.Query().ExistX(ctx) {
			t.Fatalf("alerted %s after the database was reachable again, before the agents had %s to connect", at-outage, regionLostAfter)
		}
	}
	w.run(ctx, start.Add(outage+regionLostAfter))
	if n := d.Ent.Notification.Query().CountX(ctx); n != 1 {
		t.Errorf("%d alerts once the agents didn't connect in time, want 1", n)
	}
}

func TestRegionDegraded(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	d.Ent.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	store := regions.New(d, nil)
	start := time.Now().Truncate(time.Second)
	watches := []silenceWatch{{db: d, regions: store, started: start}, {db: d, regions: store, started: start}}

	var skipping []schema.SkippedEndpoint
	connected := true
	at := time.Duration(0)
	// run passes the time in steps of silenceInterval and returns what is queued.
	run := func(span time.Duration) string {
		t.Helper()
		for end := at + span; at < end; {
			at += silenceInterval
			if connected {
				d.Ent.Worker.Create().SetID("eu/a").SetRegion("eu").SetHostname("host").SetSkipped(skipping).
					SetStartedAt(start).SetLastHeartbeat(start.Add(at)).
					OnConflictColumns(entworker.FieldID).UpdateLastHeartbeat().UpdateSkipped().ExecX(ctx)
			}
			for i := range watches {
				if err := watches[i].checkRegions(ctx, start.Add(at)); err != nil {
					t.Fatal(err)
				}
			}
		}
		var sent []string
		for _, n := range d.Ent.Notification.Query().Order(notification.ByID()).AllX(ctx) {
			var ev notify.Event
			if err := json.Unmarshal(n.Event, &ev); err != nil {
				t.Fatal(err)
			}
			sent = append(sent, ev.Target+": "+ev.Title())
			if ev.Kind == notify.Triggered && ev.Status == "degraded" && !strings.Contains(ev.Error, "2 of its endpoints, such as shop/web: unknown field") {
				t.Errorf("error %q", ev.Error)
			}
		}
		d.Ent.Notification.Delete().ExecX(ctx)
		return strings.Join(sent, ", ")
	}
	expect := func(span time.Duration, want string) {
		t.Helper()
		if got := run(span); got != want {
			t.Errorf("by %s: sent %q, want %q", at, got, want)
		}
	}
	skipped := []schema.SkippedEndpoint{{Endpoint: "shop/web", Reason: "unknown field"}, {Endpoint: "api", Reason: "unknown field"}}
	const (
		degraded  = "ops: Region eu is degraded"
		recovered = "ops: Region eu is no longer degraded"
	)

	expect(time.Minute, "")
	skipping = skipped
	expect(regionDegradedAfter, "")
	expect(silenceInterval, degraded)
	expect(time.Hour, "")
	for range 10 {
		skipping = nil
		expect(regionDegradedAfter-silenceInterval, "")
		skipping = skipped
		expect(regionDegradedAfter-silenceInterval, "")
	}

	// An agent that just connected hasn't reported what it can't check yet.
	connected = false
	expect(time.Minute, "")
	connected, skipping = true, nil
	expect(silenceInterval, "")
	skipping = skipped
	expect(time.Hour, "")

	connected = false
	expect(time.Hour, "ops: Region eu is down")
	connected, skipping = true, nil
	expect(silenceInterval, "ops: Region eu is no longer down, but still degraded")
	expect(regionDegradedAfter, recovered)
	expect(time.Hour, "")

	// A target added while the region is degraded.
	d.Ent.Region.Update().ClearAlertTargets().ExecX(ctx)
	skipping = skipped
	expect(time.Hour, "")
	d.Ent.Region.Update().SetAlertTargets([]string{"ops"}).ExecX(ctx)
	expect(time.Hour, degraded)
	skipping = nil
	expect(time.Hour, recovered)
}
