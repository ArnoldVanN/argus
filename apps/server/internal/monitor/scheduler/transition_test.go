package scheduler

import (
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
)

func TestNextThresholds(t *testing.T) {
	spec := &config.Endpoint{
		Key: "api", FailureThreshold: 2, SuccessThreshold: 1,
		Alerts: []config.Alert{{Target: "slack", FailureThreshold: 3, SuccessThreshold: 2}},
	}
	s, r := state{Status: "unknown"}, regionState{Status: "unknown"}
	var all []notify.Event
	step := func(ok bool) {
		var evs []notify.Event
		out := checker.Outcome{Success: ok, Error: "boom", CheckedAt: time.Now()}
		r = nextRegion(r, s.Triggered, out, spec)
		s, evs = next(s, r, nil, out, spec)
		all = append(all, evs...)
	}

	step(true)
	if s.Status != "up" {
		t.Fatalf("status = %s after first success, want up", s.Status)
	}
	step(false)
	if s.Status != "up" {
		t.Fatalf("status = %s after 1 failure with threshold 2, want up", s.Status)
	}
	step(false)
	if s.Status != "down" {
		t.Fatalf("status = %s after 2 failures, want down", s.Status)
	}
	if len(all) != 0 {
		t.Fatalf("alert fired before its threshold: %+v", all)
	}
	step(false)
	step(false)
	if len(all) != 1 || all[0].Kind != notify.Triggered {
		t.Fatalf("want exactly one trigger after 4 failures, got %+v", all)
	}
	step(true)
	if s.Status != "up" || len(all) != 1 {
		t.Fatalf("resolved too early: status=%s events=%+v", s.Status, all)
	}
	step(true)
	if len(all) != 2 || all[1].Kind != notify.Resolved {
		t.Fatalf("want resolve after 2 successes, got %+v", all)
	}
	step(true)
	if len(all) != 2 {
		t.Fatalf("resolve fired twice: %+v", all)
	}
}

func TestNextCarriesAlertTarget(t *testing.T) {
	spec := &config.Endpoint{
		Key: "fleet", FailureThreshold: 1, SuccessThreshold: 1,
		Alerts: []config.Alert{{Target: "org-42", FailureThreshold: 1, SuccessThreshold: 1}},
	}
	out := checker.Outcome{Success: false, CheckedAt: time.Now()}
	_, evs := next(state{Status: "up"}, nextRegion(regionState{Status: "up"}, nil, out, spec), nil, out, spec)
	if len(evs) != 1 || evs[0].Target != "org-42" {
		t.Fatalf("events = %+v, want one for target org-42", evs)
	}
}

func TestNextQuorum(t *testing.T) {
	up, down := regionState{Status: "up", Failing: []bool{false}}, regionState{Status: "down", Failing: []bool{true}}
	on := func(p presence, rs ...regionState) []otherRegion {
		var out []otherRegion
		for _, r := range rs {
			out = append(out, otherRegion{r, p})
		}
		return out
	}
	none := regionState{Status: "unknown"}
	for _, tc := range []struct {
		name   string
		prev   string
		quorum int
		cur    regionState
		others []otherRegion
		want   string
		alerts int
	}{
		{"one of three", "up", 0, down, on(reporting, up, up), "disrupted", 0},
		{"two of three", "up", 0, down, on(reporting, down, up), "down", 1},
		{"two of three with quorum 3", "up", 3, down, on(reporting, down, up), "disrupted", 0},
		{"quorum 1", "up", 1, down, on(reporting, up, up), "down", 1},
		{"others silent", "up", 0, down, on(silent, up, up), "down", 1},
		{"others not reported yet", "unknown", 0, down, on(pending, none, none), "disrupted", 0},
		{"up before the others report", "unknown", 0, up, on(pending, none, none), "up", 0},
		{"pending region was failing", "up", 0, down, on(pending, down, up), "disrupted", 0},
		{"disrupted, failing region pending", "disrupted", 0, up, on(pending, down, up), "disrupted", 0},
		{"disrupted, failing region silent", "disrupted", 0, up, on(silent, down, up), "up", 0},
		{"disrupted, recovered", "disrupted", 0, up, on(reporting, up, up), "up", 0},
		{"outage, failing regions pending", "down", 0, up, on(pending, down, down), "down", 0},
		{"outage, failing regions silent", "down", 0, up, on(silent, down, down), "up", 1},
		{"outage, one failing and one silent", "down", 0, up, append(on(reporting, down), on(silent, down)...), "down", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := &config.Endpoint{Quorum: tc.quorum, Alerts: []config.Alert{{Target: "test", FailureThreshold: 1, SuccessThreshold: 1}}}
			out := checker.Outcome{Success: tc.cur.Status == "up", CheckedAt: time.Now()}
			n, evs := next(state{Status: tc.prev, Triggered: []bool{tc.prev == "down"}}, tc.cur, tc.others, out, spec)
			if n.Status != tc.want || len(evs) != tc.alerts {
				t.Errorf("status %s with %d alerts, want %s with %d", n.Status, len(evs), tc.want, tc.alerts)
			}
		})
	}
}

func TestOtherRegions(t *testing.T) {
	now := time.Now()
	spec := &config.Endpoint{Interval: config.Duration(time.Minute), Regions: []string{"home", "eu", "us"}}
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(d time.Duration) *ent.RegionState {
		return &ent.RegionState{Status: "up", LastCheckedAt: ago(d)}
	}
	last := func(d time.Duration, awaited map[string]time.Time) *ent.EndpointState {
		t := ago(d)
		return &ent.EndpointState{LastCheckedAt: &t, AwaitedRegions: awaited}
	}
	resume := ago(30 * time.Second)
	for _, tc := range []struct {
		name      string
		regions   map[string]*ent.RegionState
		st        *ent.EndpointState
		resumedAt *time.Time
		eu, us    presence
	}{
		{"both reporting", map[string]*ent.RegionState{"eu": at(time.Minute), "us": at(time.Minute)}, last(time.Minute, nil), nil, reporting, reporting},
		{"one silent", map[string]*ent.RegionState{"eu": at(time.Minute), "us": at(time.Hour)}, last(time.Minute, nil), nil, reporting, silent},
		{"new endpoint", nil, &ent.EndpointState{}, nil, pending, pending},
		{"new region", map[string]*ent.RegionState{"eu": at(time.Minute)}, last(time.Minute, nil), nil, reporting, pending},
		{"never reported", nil, last(time.Minute, map[string]time.Time{"eu": ago(time.Hour), "us": ago(time.Hour)}), nil, silent, silent},
		{"after downtime", map[string]*ent.RegionState{"eu": at(time.Hour), "us": at(time.Hour)}, last(time.Hour, nil), nil, pending, pending},
		{"short downtime", map[string]*ent.RegionState{"eu": at(130 * time.Second), "us": at(170 * time.Second)}, last(110*time.Second, nil), nil, reporting, pending},
		{"just resumed", map[string]*ent.RegionState{"eu": at(time.Minute), "us": at(time.Second)}, last(time.Second, nil), &resume, pending, reporting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			others, awaited := otherRegions(spec, "home", tc.regions, tc.st, now, tc.resumedAt)
			if others[0].Presence != tc.eu || others[1].Presence != tc.us {
				t.Errorf("eu %v and us %v, want %v and %v", others[0].Presence, others[1].Presence, tc.eu, tc.us)
			}
			for i, name := range []string{"eu", "us"} {
				if _, ok := awaited[name]; !ok && others[i].Presence == pending {
					t.Errorf("%s is pending but not awaited", name)
				}
			}
		})
	}
}
