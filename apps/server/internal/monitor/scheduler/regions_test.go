package scheduler

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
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

func TestQuorumAfterDowntime(t *testing.T) {
	r := newRegionRig(t, "home", "eu", "us")
	r.record(0, "home", true)
	r.record(0, "eu", true)
	r.record(0, "us", false)
	r.expect("one region failing", endpointstate.StatusUp, 0)

	r.record(10, "us", false)
	r.record(11, "us", false)
	r.expect("the others not back yet", endpointstate.StatusUp, 0)
	r.record(12, "us", false)
	r.record(13, "us", false)
	r.expect("the others stayed silent", endpointstate.StatusDown, 1)
}

func TestQuorumAfterAddingRegions(t *testing.T) {
	r := newRegionRig(t, "home")
	r.record(0, "home", true)
	r.spec.Regions = []string{"eu", "us"}
	r.record(1, "eu", false)
	r.expect("us not reported yet", endpointstate.StatusUp, 0)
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
	r.expect("the silent region doesn't start an outage", endpointstate.StatusUp, 2)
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
	r.expect("recovered", endpointstate.StatusUp, 2)
}

func TestNewRegionSuccessThreshold(t *testing.T) {
	r := newRegionRig(t, "home")
	r.spec.Alerts[0].SuccessThreshold = 2
	r.record(0, "home", false)
	r.expect("down", endpointstate.StatusDown, 1)
	r.spec.Regions = []string{"home", "eu"}
	r.record(1, "eu", true)
	r.expect("one success from the new region", endpointstate.StatusUp, 1)
	r.record(1.5, "home", false)
	r.record(2, "eu", true)
	r.expect("two successes from the new region", endpointstate.StatusUp, 2)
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
