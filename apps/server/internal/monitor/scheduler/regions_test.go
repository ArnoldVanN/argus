package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/notification"
	"github.com/ArnoldVanN/argus/apps/server/ent/regionstate"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/maintenance"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/events"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/rounds"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

// regionRig records results at chosen minutes of an endpoint checked once a
// minute, so the tests can skip time.
type regionRig struct {
	t     *testing.T
	d     *db.DB
	rec   *Recorder
	ep    int
	spec  config.Endpoint
	start time.Time
}

func newRegionRig(t *testing.T, regions ...string) *regionRig {
	t.Helper()
	d := testdb.New(t)
	ctx := context.Background()
	spec := config.Endpoint{
		Key: "api", Name: "api", Type: "http", URL: "https://api", Conditions: []string{"[STATUS] == 200"},
		Interval: config.Duration(time.Minute), Timeout: config.Duration(time.Second),
		FailureThreshold: 1, SuccessThreshold: 1, Regions: regions,
		Alerts: []config.Alert{{Target: "test", FailureThreshold: 1, SuccessThreshold: 1}},
	}
	if err := jobs.SyncConfig(ctx, d, &config.Config{Endpoints: []config.Endpoint{spec}, Hash: "1"}, 1, "test"); err != nil {
		t.Fatal(err)
	}
	return &regionRig{
		t: t, d: d, rec: &Recorder{DB: d}, spec: spec,
		ep:    d.Ent.Endpoint.Query().Where(endpoint.Key("api")).OnlyX(ctx).ID,
		start: time.Now().Add(-2 * time.Hour).Truncate(time.Second),
	}
}

func (r *regionRig) setRegions(regions ...string) {
	r.spec.Regions = regions
	r.d.Ent.Endpoint.UpdateOneID(r.ep).SetRegions(regions).ExecX(context.Background())
}

func (r *regionRig) at(minute float64) time.Time {
	return r.start.Add(time.Duration(minute * float64(time.Minute)))
}

func (r *regionRig) record(minute float64, region string, ok bool) bool {
	r.t.Helper()
	at := r.at(minute)
	stored, err := r.rec.Record(context.Background(), r.ep, &r.spec, region, at.UnixMilli(), checker.Outcome{CheckedAt: at, Success: ok})
	if err != nil {
		r.t.Fatalf("record %s at %v: %v", region, minute, err)
	}
	return stored
}

func (r *regionRig) state() *ent.EndpointState {
	return r.d.Ent.EndpointState.Query().Where(endpointstate.EndpointID(r.ep)).OnlyX(context.Background())
}

func (r *regionRig) expect(when string, status endpointstate.Status, notifications int) {
	r.t.Helper()
	if s := r.state().Status; s != status {
		r.t.Errorf("%s: status = %s, want %s", when, s, status)
	}
	if n := r.d.Ent.Notification.Query().CountX(context.Background()); n != notifications {
		r.t.Errorf("%s: %d notifications, want %d", when, n, notifications)
	}
}

func TestResolvedAlertSaysDisrupted(t *testing.T) {
	for _, euRecovers := range []bool{false, true} {
		r := newRegionRig(t, "home", "eu")
		r.record(0, "home", false)
		r.record(0, "eu", false)
		if euRecovers {
			r.spec.Quorum = 1
			r.record(1, "eu", true)
		}
		r.record(1, "home", true)

		rows := r.d.Ent.Notification.Query().Order(ent.Asc(notification.FieldID)).AllX(context.Background())
		if len(rows) != 2 {
			t.Fatalf("eu recovers %v: %d notifications, want 2", euRecovers, len(rows))
		}
		want := "disrupted"
		if euRecovers {
			want = "up"
		}
		var ev notify.Event
		if err := json.Unmarshal(rows[1].Event, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Kind != notify.Resolved || ev.PreviousStatus != "down" || ev.Status != want {
			t.Errorf("eu recovers %v: %s event from %s to %s, want resolved from down to %s", euRecovers, ev.Kind, ev.PreviousStatus, ev.Status, want)
		}
	}
}

func TestDegradedIsStored(t *testing.T) {
	r := newRegionRig(t, "home")
	degraded := func(minute float64) *events.Update {
		at := r.at(minute)
		u, err := r.rec.apply(context.Background(), regionResult{
			EndpointID: r.ep, Spec: &r.spec, Region: "home", Slot: at.UnixMilli(),
			Outcome: checker.Outcome{CheckedAt: at, Success: true, Degraded: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	r.record(0, "home", true)
	if u := degraded(1); u.Status != "degraded" || u.Successes != 1 {
		t.Errorf("live update has status %s and %d successes, want degraded and 1", u.Status, u.Successes)
	}
	r.expect("degraded", endpointstate.StatusDegraded, 1)
	degraded(2)
	r.expect("still degraded", endpointstate.StatusDegraded, 1)
	r.record(3, "home", false)
	r.expect("down", endpointstate.StatusDown, 2)
	degraded(4)
	r.expect("degraded again", endpointstate.StatusDegraded, 3)
	r.record(5, "home", true)
	r.expect("recovered", endpointstate.StatusUp, 4)
}

// TestDowntime records a check every minute and lists the downtime in minutes
// of each resolved event. The checks are o healthy, d degraded and x failed.
func TestDowntime(t *testing.T) {
	r := newRegionRig(t, "home")
	r.rec.Maintenance = &maintenance.Cache{Ent: r.d.Ent}
	off := false
	after := func(failures, successes int) config.Alert {
		return config.Alert{Target: "test", FailureThreshold: failures, SuccessThreshold: successes}
	}
	onlyDown := after(1, 1)
	onlyDown.SendOnDegraded = &off
	minute, sent := 0.0, 0
	for _, tc := range []struct {
		name             string
		successThreshold int
		alerts           []config.Alert
		checks           string
		// Start and end of a maintenance window, in checks.
		window [2]float64
		want   []float64
	}{
		{"down", 1, []config.Alert{after(1, 1)}, "oxxxo", [2]float64{}, []float64{3}},
		{"down, then degraded", 1, []config.Alert{after(1, 1)}, "oxxdddo", [2]float64{}, []float64{2, 0}},
		{"two outages without being healthy in between", 1, []config.Alert{after(1, 1)}, "oxxdxdo", [2]float64{}, []float64{2, 1, 0}},
		{"two outages", 1, []config.Alert{after(1, 1)}, "oxxoxo", [2]float64{}, []float64{2, 1}},
		{"two outages, degraded in between", 1, []config.Alert{onlyDown}, "oxxdxdo", [2]float64{}, []float64{2, 1}},
		{"resolved after the endpoint is up", 1, []config.Alert{after(1, 3)}, "oxxooo", [2]float64{}, []float64{2}},
		{"resolved while the endpoint is down", 3, []config.Alert{after(1, 1)}, "oxxooo", [2]float64{}, []float64{2}},
		{"degraded after an outage without an alert", 1, []config.Alert{after(2, 1)}, "oxddo", [2]float64{}, []float64{0}},
		{"two alerts, one ignores degraded", 1, []config.Alert{onlyDown, after(1, 1)}, "oxxddxdo", [2]float64{}, []float64{2, 2, 1, 1, 0}},
		{"maintenance", 1, []config.Alert{after(1, 1)}, "oxxxxxxxo", [2]float64{3.5, 7.5}, []float64{3}},
		{"up right after maintenance", 1, []config.Alert{after(1, 1)}, "oxxxxxxo", [2]float64{3.25, 7.5}, []float64{1.75}},
		{"maintenance between two checks", 1, []config.Alert{after(1, 1)}, "oxxo", [2]float64{2.25, 2.75}, []float64{1.5}},
	} {
		r.spec.SuccessThreshold, r.spec.Alerts = tc.successThreshold, tc.alerts
		if tc.window[1] > 0 {
			w, _ := json.Marshal(config.Maintenance{
				Endpoints: []string{"api"},
				Start:     r.at(minute + tc.window[0]).Format(time.RFC3339),
				End:       r.at(minute + tc.window[1]).Format(time.RFC3339),
			})
			r.d.Ent.MaintenanceWindow.Create().SetKey(fmt.Sprintf("w%v", minute)).SetSpec(w).SetSource("api").ExecX(context.Background())
		}
		for _, c := range tc.checks {
			minute++
			at := r.at(minute)
			out := checker.Outcome{CheckedAt: at, Success: c != 'x', Degraded: c == 'd'}
			if _, err := r.rec.Record(context.Background(), r.ep, &r.spec, "home", at.UnixMilli(), out); err != nil {
				t.Fatal(err)
			}
		}
		rows := r.d.Ent.Notification.Query().Order(ent.Asc(notification.FieldID)).AllX(context.Background())
		var got []float64
		for _, row := range rows[sent:] {
			var ev notify.Event
			if err := json.Unmarshal(row.Event, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Kind == notify.Resolved {
				got = append(got, float64(ev.DowntimeMs)/float64(time.Minute.Milliseconds()))
			}
		}
		sent = len(rows)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: downtimes of %v minutes, want %v", tc.name, got, tc.want)
		}
	}
}

func TestQuorumAfterDowntime(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	r.record(0, "home", true)
	r.record(0, "eu", true)
	r.record(0, "us", false)
	r.expect("one region failing", endpointstate.StatusDisrupted, 0)

	r.record(10, "us", false)
	r.record(11, "us", false)
	r.expect("the others not back yet", endpointstate.StatusDisrupted, 0)
	r.record(12, "us", false)
	r.record(13, "us", false)
	r.expect("the others stayed silent", endpointstate.StatusDown, 1)
}

func TestQuorumAfterAddingRegions(t *testing.T) {
	r := newRegionRig(t, "home")
	r.record(0, "home", true)
	r.setRegions("eu", "us")
	r.record(1, "eu", false)
	r.expect("us not reported yet", endpointstate.StatusDisrupted, 0)
	r.record(2, "eu", false)
	r.record(3, "eu", false)
	r.record(4, "eu", false)
	r.expect("us never reported", endpointstate.StatusDown, 1)
}

func TestSilentRegionKeepsOutage(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	r.record(0, "us", true)
	r.record(0, "home", false)
	r.record(0, "eu", false)
	r.expect("two regions failing", endpointstate.StatusDown, 1)
	for m := 1.0; m <= 5; m++ {
		r.record(m, "home", false)
		r.record(m, "us", true)
	}
	r.expect("one of them silent", endpointstate.StatusDown, 1)
	r.record(6, "home", true)
	r.expect("every reporting region healthy", endpointstate.StatusUp, 2)

	r.record(7, "us", true)
	r.record(7, "home", false)
	r.expect("the silent region doesn't start an outage", endpointstate.StatusDisrupted, 2)
}

func TestOutageAcrossDowntime(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	r.record(0, "us", true)
	r.record(0, "home", false)
	r.record(0, "eu", false)
	r.record(10, "us", true)
	r.expect("healthy region back first", endpointstate.StatusDown, 1)
	r.record(10.1, "home", false)
	r.record(10.2, "eu", false)
	r.expect("still failing", endpointstate.StatusDown, 1)
	r.record(11, "home", true)
	r.expect("only eu still failing", endpointstate.StatusDisrupted, 2)
}

func TestNewRegionSuccessThreshold(t *testing.T) {
	r := newRegionRig(t, "home")
	r.spec.Alerts[0].SuccessThreshold = 2
	r.record(0, "home", false)
	r.expect("down", endpointstate.StatusDown, 1)
	r.setRegions("home", "eu")
	r.record(1, "eu", true)
	r.expect("one success from the new region", endpointstate.StatusDisrupted, 1)
	r.record(1.5, "home", false)
	r.record(2, "eu", true)
	r.expect("two successes from the new region", endpointstate.StatusDisrupted, 2)
}

// TestAlertsChangeDuringOutage edits the alerts after slack was sent one, but
// before email's failure threshold. Only slack is sent the recovery, once
// neither region is down.
func TestAlertsChangeDuringOutage(t *testing.T) {
	slack := config.Alert{Target: "slack", FailureThreshold: 1, SuccessThreshold: 1}
	slackLater := config.Alert{Target: "slack", FailureThreshold: 5, SuccessThreshold: 1}
	email := config.Alert{Target: "email", FailureThreshold: 5, SuccessThreshold: 1}
	pager := config.Alert{Target: "pager", FailureThreshold: 5, SuccessThreshold: 1}
	for _, tc := range []struct {
		name          string
		before, after []config.Alert
		wantResolved  bool
	}{
		{"swapped", []config.Alert{slack, email}, []config.Alert{email, slack}, true},
		{"earlier alert removed", []config.Alert{email, slack}, []config.Alert{slack}, true},
		{"alert added before it", []config.Alert{slack}, []config.Alert{pager, slack}, true},
		{"alert added before two to the same target", []config.Alert{slack, slackLater}, []config.Alert{email, slack, slackLater}, true},
		{"triggered alert removed", []config.Alert{slack, email}, []config.Alert{email}, false},
		{"target replaced", []config.Alert{slack}, []config.Alert{email}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRegionRig(t, "home", "eu")
			r.spec.Quorum, r.spec.Alerts = 1, tc.before
			r.record(0, "home", false)
			r.record(0, "eu", false)
			r.expect("down", endpointstate.StatusDown, 1)

			r.spec.Alerts = tc.after
			r.record(1, "home", true)
			r.expect("eu still down", endpointstate.StatusDown, 1)
			r.record(2, "eu", true)

			rows := r.d.Ent.Notification.Query().Order(ent.Asc(notification.FieldID)).AllX(context.Background())
			if gotResolved := len(rows) == 2; gotResolved != tc.wantResolved || len(rows) > 2 {
				t.Fatalf("%d notifications, want a recovery: %v", len(rows), tc.wantResolved)
			}
			if !tc.wantResolved {
				return
			}
			var ev notify.Event
			if err := json.Unmarshal(rows[1].Event, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Kind != notify.Resolved || ev.Target != "slack" || ev.DowntimeMs != (2*time.Minute).Milliseconds() {
				t.Errorf("%s event to %s after %d ms, want resolved to slack after 2 minutes", ev.Kind, ev.Target, ev.DowntimeMs)
			}
		})
	}
}

// TestTargetReplacedDuringOutage replaces the target of a triggered alert after
// two minutes of downtime. The endpoint is down for two more.
func TestTargetReplacedDuringOutage(t *testing.T) {
	r := newRegionRig(t, "home")
	r.spec.Alerts = []config.Alert{{Target: "slack", FailureThreshold: 3, SuccessThreshold: 1}}
	for minute := range 3 {
		r.record(float64(minute), "home", false)
	}
	r.spec.Alerts = []config.Alert{{Target: "email", FailureThreshold: 3, SuccessThreshold: 1}}
	r.record(3, "home", false)
	r.record(4, "home", true)

	var got []string
	for _, row := range r.d.Ent.Notification.Query().Order(ent.Asc(notification.FieldID)).AllX(context.Background()) {
		var ev notify.Event
		if err := json.Unmarshal(row.Event, &ev); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s after %v", ev.Target, ev.Kind, time.Duration(ev.DowntimeMs)*time.Millisecond))
	}
	want := []string{"slack triggered after 0s", "email triggered after 0s", "email resolved after 2m0s"}
	if !slices.Equal(got, want) {
		t.Errorf("sent %q, want %q", got, want)
	}
}

func TestLateResult(t *testing.T) {
	r := newRegionRig(t, "home", "eu")
	r.spec.Quorum = 1
	r.record(1, "home", false)
	r.record(0.9, "eu", true)
	if got := *r.state().LastCheckedAt; !got.Equal(r.at(1)) {
		t.Errorf("last_checked_at = %s after a late result, want %s", got, r.at(1))
	}

	r.d.Ent.Endpoint.UpdateOneID(r.ep).SetResumedAt(r.at(5)).ExecX(context.Background())
	r.record(5.1, "home", false)
	r.expect("failing since the resume", endpointstate.StatusDown, 2)
	if r.record(4.9, "eu", true) {
		t.Error("stored a result from before the resume")
	}
	r.record(6.1, "home", false)
	r.expect("still failing", endpointstate.StatusDown, 2)
}

// TestRecordLate adds the results of a region that was disconnected for ten
// minutes to an endpoint that home kept checking.
func TestRecordLate(t *testing.T) {
	r := newRegionRig(t, "home", "eu")
	ctx := context.Background()
	record := func(minute int, region string, ok, late bool) *events.Update {
		t.Helper()
		u, err := r.rec.apply(ctx, regionResult{
			EndpointID: r.ep, Spec: &r.spec, Region: region, Slot: int64(minute), Late: late,
			Outcome: checker.Outcome{CheckedAt: r.at(float64(minute)), Success: ok},
		})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	record(0, "eu", true, false)
	for minute := range 10 {
		record(minute, "home", minute != 8, false)
	}
	r.expect("eu is silent", endpointstate.StatusUp, 2) // home alone took it down at 8 and recovered
	before := r.state()
	regions := r.d.Ent.RegionState.Query().AllX(ctx)

	for _, tc := range []struct {
		minute            int
		ok                bool
		checks, successes int32
	}{
		{7, false, 1, 1}, // only eu failed
		{8, true, 1, 1},  // only home failed, which had been enough without eu
		{9, true, 1, 1},
		{15, false, 1, 0}, // no other region reported
		{16, true, 1, 1},
	} {
		u := record(tc.minute, "eu", tc.ok, true)
		if u == nil || u.Checks != tc.checks || u.Successes != tc.successes {
			t.Errorf("minute %d counts as %+v, want %d of %d checks successful", tc.minute, u, tc.successes, tc.checks)
		}
	}
	if u := record(9, "eu", false, true); u != nil {
		t.Error("a second late result for a slot was stored")
	}
	r.expect("late results", endpointstate.StatusUp, 2)
	if after := r.state(); after.String() != before.String() {
		t.Errorf("late results changed the state from\n%s to\n%s", before, after)
	}
	for i, rs := range r.d.Ent.RegionState.Query().AllX(ctx) {
		if rs.String() != regions[i].String() {
			t.Errorf("late results changed the region state from\n%s to\n%s", regions[i], rs)
		}
	}

	record(20, "home", true, false)
	record(20, "eu", true, false)
	if u := record(17, "eu", false, false); u == nil {
		t.Error("a result older than the region's last wasn't stored")
	}
	r.expect("a result older than the region's last", endpointstate.StatusUp, 2)
}

func TestReaddedRegionStartsFresh(t *testing.T) {
	r := newRegionRig(t, "home")
	r.spec.Alerts[0].FailureThreshold = 3
	r.record(0, "home", false)
	r.record(1, "home", false)
	r.setRegions("eu")
	r.record(2, "eu", true)
	r.setRegions("home")
	r.record(3, "home", false)
	r.expect("first failure since it was added back", endpointstate.StatusDown, 0)
}

// TestAddedRegionKeepsCounts has a check from home finish with the definition
// from before a region was added.
func TestAddedRegionKeepsCounts(t *testing.T) {
	r := newRegionRig(t, "home")
	r.record(0, "home", true)
	old := r.spec
	r.setRegions("home", "eu")
	r.record(1, "eu", false)
	updated := r.spec
	r.spec = old
	r.record(1, "home", true)
	r.spec = updated
	r.record(2, "eu", false)
	eu := r.d.Ent.RegionState.Query().Where(regionstate.Region("eu")).OnlyX(context.Background())
	if eu.ConsecutiveFailures != 2 {
		t.Errorf("eu counts %d failures in a row, want 2", eu.ConsecutiveFailures)
	}
}

// TestUptimeFollowsQuorum checks how each round of results counts, and that
// the rollup agrees with the live updates.
func TestUptimeFollowsQuorum(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	type check struct {
		region string
		ok     bool
	}
	var live rounds.Counts
	for i, round := range []struct {
		name              string
		results           []check
		checks, successes int32
	}{
		{"all healthy", []check{{"home", true}, {"eu", true}, {"us", true}}, 1, 1},
		{"one failing", []check{{"us", false}, {"home", true}, {"eu", true}}, 1, 1},
		{"two failing, the healthy region first", []check{{"home", true}, {"eu", false}, {"us", false}}, 1, 0},
		{"eu missed one check", []check{{"home", false}, {"us", true}}, 1, 1},
		{"eu missed two checks", []check{{"home", false}, {"us", true}}, 1, 1},
		{"eu silent, home still failing", []check{{"home", false}, {"us", true}}, 1, 0},
		{"recovered", []check{{"home", true}, {"eu", true}, {"us", true}}, 1, 1},
		{"home in maintenance, eu checked after it", []check{{"home", false}, {"eu", true}}, 0, 0},
		{"only a failure reported", []check{{"home", false}}, 0, 0},
	} {
		var got rounds.Counts
		for j, c := range round.results {
			at := r.at(float64(i) + float64(j)/10)
			u, err := r.rec.apply(context.Background(), regionResult{
				EndpointID: r.ep, Spec: &r.spec, Region: c.region, Slot: int64(i),
				Outcome:       checker.Outcome{CheckedAt: at, Success: c.ok, ResponseTime: 100 * time.Millisecond},
				InMaintenance: c.region == "home" && strings.HasPrefix(round.name, "home in maintenance"),
			})
			if err != nil {
				t.Fatal(err)
			}
			got = rounds.Counts{Checks: u.Checks, Successes: u.Successes, Maintenance: u.Maintenance}
		}
		if got.Checks != round.checks || got.Successes != round.successes {
			t.Errorf("%s: %d of %d checks succeeded, want %d of %d", round.name, got.Successes, got.Checks, round.successes, round.checks)
		}
		live.Checks += got.Checks
		live.Successes += got.Successes
		live.Maintenance += got.Maintenance
	}

	if err := jobs.RollupWindow(context.Background(), r.d, map[string]string{"5m": "1 day", "1h": "1 day"}); err != nil {
		t.Fatal(err)
	}
	if live.Maintenance != 1 {
		t.Errorf("%d rounds in maintenance, want 1", live.Maintenance)
	}
	for _, res := range []string{"5m", "1h", "1d"} {
		var checks, successes, maintenance int32
		var rtSum int64
		if err := r.d.SQL.QueryRow(`SELECT sum(checks), sum(successes), sum(maintenance), sum(rt_sum_ms) FROM rollups WHERE resolution = $1 AND region = ''`, res).Scan(&checks, &successes, &maintenance, &rtSum); err != nil {
			t.Fatal(err)
		}
		if checks != live.Checks || successes != live.Successes || maintenance != live.Maintenance || rtSum != 100*int64(successes) {
			t.Errorf("%s rollups: %d of %d checks taking %d ms and %d in maintenance, want %+v at 100 ms each", res, successes, checks, rtSum, maintenance, live)
		}
	}
}

// TestRollupKeepsStraddlingSlot rolls up a slot whose first result is just
// before the window, which must stay in the bucket before it.
func TestRollupKeepsStraddlingSlot(t *testing.T) {
	r := newRegionRig(t, "home", "eu")
	edge := time.Now().UTC().Truncate(5 * time.Minute).Add(-time.Hour)
	for i, region := range []string{"home", "eu"} {
		at := edge.Add(time.Duration(i*2-1) * 10 * time.Second)
		if _, err := r.rec.Record(context.Background(), r.ep, &r.spec, region, 1, checker.Outcome{CheckedAt: at, Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, lookback := range []string{"1 day", "1 hour"} {
		if err := jobs.RollupWindow(context.Background(), r.d, map[string]string{"5m": lookback}); err != nil {
			t.Fatal(err)
		}
		var checks int
		if err := r.d.SQL.QueryRow(`SELECT sum(checks) FROM rollups WHERE resolution = '5m' AND region = ''`).Scan(&checks); err != nil {
			t.Fatal(err)
		}
		if checks != 1 {
			t.Errorf("after a rollup of %s: %d checks, want 1", lookback, checks)
		}
	}
}

// TestLateResultKeepsBucket rolls up a round before and after a slow region
// adds a result with an earlier time, from the bucket before.
func TestLateResultKeepsBucket(t *testing.T) {
	r := newRegionRig(t, "home", "eu")
	edge := time.Now().UTC().Truncate(5 * time.Minute).Add(-time.Hour)
	for i, region := range []string{"eu", "home"} {
		at := edge.Add(time.Duration(1-i*2) * 10 * time.Second)
		if _, err := r.rec.Record(context.Background(), r.ep, &r.spec, region, 1, checker.Outcome{CheckedAt: at, Success: true}); err != nil {
			t.Fatal(err)
		}
		if err := jobs.Rollup(context.Background(), r.d); err != nil {
			t.Fatal(err)
		}
	}
	for _, res := range []string{"5m", "1h", "1d"} {
		var checks int
		if err := r.d.SQL.QueryRow(`SELECT sum(checks) FROM rollups WHERE resolution = $1 AND region = ''`, res).Scan(&checks); err != nil {
			t.Fatal(err)
		}
		if checks != 1 {
			t.Errorf("%s rollups count %d checks, want 1", res, checks)
		}
	}
}

// TestRoundFailsWhileDown checks the first results after argus was down during
// an outage: while the status stays down, the rounds have to fail too.
func TestRoundFailsWhileDown(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	for _, region := range r.spec.Regions {
		r.record(0, region, false)
	}
	u, err := r.rec.apply(context.Background(), regionResult{
		EndpointID: r.ep, Spec: &r.spec, Region: "home", Slot: 20,
		Outcome: checker.Outcome{CheckedAt: r.at(20), Success: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if u.Status != "down" || u.Checks != 1 || u.Successes != 0 {
		t.Errorf("eu and us awaited: %s with %d of %d checks successful, want down with 0 of 1", u.Status, u.Successes, u.Checks)
	}
	r.record(20.1, "eu", true)
	r.record(20.2, "us", true)
	r.expect("all recovered", endpointstate.StatusUp, 2)
}

// TestRecordDuringDelete records a result while the endpoint is being deleted,
// after the delete has locked the endpoint but not yet its state.
func TestRecordDuringDelete(t *testing.T) {
	r := newRegionRig(t, "home")
	r.record(0, "home", true)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	del, err := r.d.SQL.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer del.Rollback()
	if _, err := del.ExecContext(ctx, `SELECT 1 FROM endpoints WHERE id = $1 FOR UPDATE`, r.ep); err != nil {
		t.Fatal(err)
	}
	type recorded struct {
		stored bool
		err    error
	}
	done := make(chan recorded, 1)
	go func() {
		stored, err := r.rec.Record(ctx, r.ep, &r.spec, "home", 1, checker.Outcome{CheckedAt: r.at(1), Success: true})
		done <- recorded{stored, err}
	}()
	for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
		if err := r.d.SQL.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := del.ExecContext(ctx, `DELETE FROM endpoints WHERE id = $1`, r.ep); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if err := del.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.stored || got.err != nil {
		t.Errorf("recorded for a deleted endpoint: stored %v, err %v", got.stored, got.err)
	}
}

func TestConcurrentRegions(t *testing.T) {
	var regions []string
	for i := range 24 {
		regions = append(regions, fmt.Sprintf("r%d", i))
	}
	r := newRegionRig(t, regions...)
	for m := range 5 {
		at := r.at(float64(m))
		var wg sync.WaitGroup
		for _, region := range regions {
			wg.Go(func() {
				if _, err := r.rec.Record(context.Background(), r.ep, &r.spec, region, at.UnixMilli(), checker.Outcome{CheckedAt: at}); err != nil {
					t.Errorf("%s: %v", region, err)
				}
			})
		}
		wg.Wait()
	}
	for _, rs := range r.d.Ent.RegionState.Query().AllX(context.Background()) {
		if rs.ConsecutiveFailures != 5 {
			t.Errorf("%s counted %d failures, want 5", rs.Region, rs.ConsecutiveFailures)
		}
	}
	r.expect("all failing", endpointstate.StatusDown, 1)
}
