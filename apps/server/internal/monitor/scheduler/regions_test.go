package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/notification"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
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
		var ev notify.Event
		if err := json.Unmarshal(rows[1].Event, &ev); err != nil {
			t.Fatal(err)
		}
		if ev.Kind != notify.Resolved || ev.Disrupted == euRecovers {
			t.Errorf("eu recovers %v: %s event with disrupted %v", euRecovers, ev.Kind, ev.Disrupted)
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
	r.spec.Regions = []string{"eu", "us"}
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
	r.spec.Regions = []string{"home", "eu"}
	r.record(1, "eu", true)
	r.expect("one success from the new region", endpointstate.StatusDisrupted, 1)
	r.record(1.5, "home", false)
	r.record(2, "eu", true)
	r.expect("two successes from the new region", endpointstate.StatusDisrupted, 2)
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

func TestReaddedRegionStartsFresh(t *testing.T) {
	r := newRegionRig(t, "home")
	r.spec.Alerts[0].FailureThreshold = 3
	r.record(0, "home", false)
	r.record(1, "home", false)
	r.spec.Regions = []string{"eu"}
	r.record(2, "eu", true)
	r.spec.Regions = []string{"home"}
	r.record(3, "home", false)
	r.expect("first failure since it was added back", endpointstate.StatusDown, 0)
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
