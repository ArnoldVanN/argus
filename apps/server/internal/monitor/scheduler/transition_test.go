package scheduler

import (
	"slices"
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

// TestRegionStatus applies a series of checks from one region: o healthy, d
// degraded and x failed.
func TestRegionStatus(t *testing.T) {
	for _, tc := range []struct {
		checks                             string
		failureThreshold, successThreshold int
		want                               string
	}{
		{"o", 1, 1, "up"},
		{"d", 1, 1, "degraded"},
		{"dx", 1, 1, "down"},
		{"xd", 1, 1, "degraded"},
		{"do", 1, 1, "up"},
		{"dd", 3, 1, "unknown"},
		{"odd", 3, 1, "up"},
		{"oddd", 3, 1, "degraded"},
		{"oxxd", 3, 1, "degraded"},
		{"oxdx", 3, 1, "degraded"},
		{"odddxx", 3, 1, "degraded"},
		{"odddxxx", 3, 1, "down"},
		{"xd", 1, 2, "down"},
		{"xdo", 1, 2, "degraded"},
		{"xdoo", 1, 2, "up"},
		{"dodo", 1, 2, "degraded"},
	} {
		spec := &config.Endpoint{
			FailureThreshold: tc.failureThreshold, SuccessThreshold: tc.successThreshold,
			Alerts: []config.Alert{{FailureThreshold: tc.failureThreshold, SuccessThreshold: tc.successThreshold}},
		}
		r := regionState{Status: "unknown"}
		for _, c := range tc.checks {
			r = nextRegion(r, nil, checker.Outcome{Success: c != 'x', Degraded: c == 'd'}, spec)
		}
		if r.Status != tc.want {
			t.Errorf("%s with thresholds %d and %d: %s, want %s", tc.checks, tc.failureThreshold, tc.successThreshold, r.Status, tc.want)
		}
		if alert := r.AlertStatuses[0]; alert != tc.want && tc.want != "unknown" {
			t.Errorf("%s with alert thresholds %d and %d: %s, want %s", tc.checks, tc.failureThreshold, tc.successThreshold, alert, tc.want)
		}
	}
}

// TestAlertEvents runs rounds of checks from regions with a quorum of 2, or of
// 1 with a single region, and lists the alerts that are sent.
func TestAlertEvents(t *testing.T) {
	off := false
	byDefault, onlyDown, disrupted := config.Alert{}, config.Alert{SendOnDegraded: &off}, config.Alert{SendOnDisrupted: true}
	for _, tc := range []struct {
		name   string
		alert  config.Alert
		rounds []string
		want   []string
	}{
		{"degraded", byDefault, []string{"o", "d", "d", "o"}, []string{"API is degraded", "API is no longer degraded"}},
		{"degraded, opted out", onlyDown, []string{"o", "d", "o"}, nil},
		{"degraded, then down", byDefault, []string{"d", "x", "x", "o"}, []string{"API is degraded", "API is down", "API is back up"}},
		{"alternating between degraded and down", byDefault, []string{"x", "d", "x", "d", "o"}, []string{
			"API is down", "API is no longer down, but still degraded",
			"API is down", "API is no longer down, but still degraded", "API is no longer degraded",
		}},
		{"down, then degraded, opted out", onlyDown, []string{"x", "d", "o"}, []string{"API is down", "API is no longer down, but still degraded"}},
		{"one region down", byDefault, []string{"ooo", "xoo", "ooo"}, nil},
		{"one region down, opted in", disrupted, []string{"ooo", "xoo", "ooo"}, []string{"API is disrupted", "API is no longer disrupted"}},
		{"disrupted, then down", disrupted, []string{"xoo", "xxo", "xoo", "ooo"}, []string{"API is disrupted", "API is down", "API is no longer down, but still disrupted", "API is no longer disrupted"}},
		{"down, then one region down", byDefault, []string{"xxo", "oxo", "ooo"}, []string{"API is down", "API is no longer down, but still disrupted"}},
		{"one region slow", byDefault, []string{"doo", "ooo"}, nil},
		{"one region down and one slow", byDefault, []string{"xoo", "xdo", "xoo"}, []string{"API is degraded", "API is no longer degraded, but still disrupted"}},
		{"disrupted, then only slow", disrupted, []string{"xdo", "ddo", "ooo"}, []string{"API is disrupted", "API is no longer disrupted, but still degraded", "API is no longer degraded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.alert.FailureThreshold, tc.alert.SuccessThreshold = 1, 1
			spec := &config.Endpoint{Name: "API", FailureThreshold: 1, SuccessThreshold: 1, Alerts: []config.Alert{tc.alert}}
			s := state{Status: "unknown"}
			regions := make([]otherRegion, len(tc.rounds[0]))
			for i := range regions {
				regions[i] = otherRegion{regionState{Status: "up", Successes: 1, Healthy: 1}, reporting}
			}
			var got []string
			for _, round := range tc.rounds {
				for i, c := range round {
					out := checker.Outcome{Success: c != 'x', Degraded: c == 'd', CheckedAt: time.Now()}
					cur := nextRegion(regions[i].regionState, s.Triggered, out, spec)
					regions[i].regionState = cur
					var evs []notify.Event
					s, evs = next(s, cur, slices.Delete(slices.Clone(regions), i, i+1), out, spec)
					for _, ev := range evs {
						got = append(got, ev.Title())
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("sent %q, want %q", got, tc.want)
			}
		})
	}
}

// TestOptOutIsNoRecovery disables a status in the alert's settings while the
// alert is triggered for it, which only sends a resolve once the checks pass.
func TestOptOutIsNoRecovery(t *testing.T) {
	off := false
	region := func(status string) otherRegion {
		return otherRegion{regionState{Status: status, AlertStatuses: []string{status}}, reporting}
	}
	for _, tc := range []struct {
		name             string
		failureThreshold int
		status, sent     string
		alert            config.Alert
		out              checker.Outcome
		others           []otherRegion
		wantEvent        bool
	}{
		{"still degraded", 1, "degraded", "degraded", config.Alert{SendOnDegraded: &off}, checker.Outcome{Success: true, Degraded: true}, nil, false},
		{"degraded by the alert's threshold only", 5, "up", "degraded", config.Alert{SendOnDegraded: &off}, checker.Outcome{Success: true, Degraded: true}, nil, false},
		{"no longer degraded", 1, "degraded", "degraded", config.Alert{SendOnDegraded: &off}, checker.Outcome{Success: true}, nil, true},
		{"still disrupted", 1, "disrupted", "disrupted", config.Alert{}, checker.Outcome{Success: true}, []otherRegion{region("up"), region("down")}, false},
		{"no longer disrupted", 1, "disrupted", "disrupted", config.Alert{}, checker.Outcome{Success: true}, []otherRegion{region("up"), region("up")}, true},
	} {
		tc.alert.FailureThreshold, tc.alert.SuccessThreshold = 1, 1
		spec := &config.Endpoint{FailureThreshold: tc.failureThreshold, SuccessThreshold: 1, Alerts: []config.Alert{tc.alert}}
		cur := nextRegion(region("up").regionState, nil, tc.out, spec)
		s, evs := next(state{Status: tc.status, Triggered: []string{tc.sent}}, cur, tc.others, tc.out, spec)
		if gotEvent := len(evs) == 1; gotEvent != tc.wantEvent || s.Triggered[0] != "" {
			t.Errorf("%s: triggered for %q with events %+v, want cleared with an event %v", tc.name, s.Triggered[0], evs, tc.wantEvent)
		}
	}
}

// TestOptOutKeepsOtherStatuses disables disrupted alerts while the endpoint is
// both disrupted and degraded.
func TestOptOutKeepsOtherStatuses(t *testing.T) {
	spec := &config.Endpoint{FailureThreshold: 1, SuccessThreshold: 1, Alerts: []config.Alert{{FailureThreshold: 1, SuccessThreshold: 1}}}
	out := checker.Outcome{Success: true, Degraded: true}
	others := []otherRegion{
		{regionState{Status: "down", AlertStatuses: []string{"down"}}, reporting},
		{regionState{Status: "up", AlertStatuses: []string{"up"}}, reporting},
	}
	cur := nextRegion(regionState{Status: "up", AlertStatuses: []string{"up"}}, nil, out, spec)
	s, evs := next(state{Status: "disrupted", Triggered: []string{"disrupted"}}, cur, others, out, spec)
	if len(evs) != 0 || s.Triggered[0] != "degraded" {
		t.Errorf("triggered for %q with events %+v, want degraded without an event", s.Triggered[0], evs)
	}
}

// TestDegradedRegionsPending has a healthy region report first after a
// restart, while the two degraded regions are still expected to report.
func TestDegradedRegionsPending(t *testing.T) {
	spec := &config.Endpoint{FailureThreshold: 1, SuccessThreshold: 1, Alerts: []config.Alert{{FailureThreshold: 1, SuccessThreshold: 1, SendOnDisrupted: true}}}
	out := checker.Outcome{Success: true}
	degraded := otherRegion{regionState{Status: "degraded", AlertStatuses: []string{"degraded"}}, pending}
	for _, before := range []string{"degraded", "disrupted", "down"} {
		cur := nextRegion(regionState{Status: "up", AlertStatuses: []string{"up"}}, nil, out, spec)
		s, _ := next(state{Status: before, Triggered: []string{before}}, cur, []otherRegion{degraded, degraded}, out, spec)
		if s.Status != "degraded" || s.Triggered[0] != "degraded" {
			t.Errorf("%s before: status %s, triggered for %q, want degraded for both", before, s.Status, s.Triggered[0])
		}
	}
}

// TestResolvedHasEndpointStatus resolves an alert that needs fewer passing
// checks than the endpoint does to be up.
func TestResolvedHasEndpointStatus(t *testing.T) {
	spec := &config.Endpoint{Name: "API", FailureThreshold: 1, SuccessThreshold: 2, Alerts: []config.Alert{{FailureThreshold: 1, SuccessThreshold: 1}}}
	cur := regionState{Status: "down", Failures: 1, Unhealthy: 1, AlertStatuses: []string{"down"}}
	out := checker.Outcome{Success: true}
	_, evs := next(state{Status: "down", Triggered: []string{"down"}}, nextRegion(cur, nil, out, spec), nil, out, spec)
	if len(evs) != 1 || evs[0].Status != "down" || evs[0].Title() != "API is passing checks again" {
		t.Errorf("events = %+v, want one resolve while the endpoint is down", evs)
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
	region := func(status string) regionState {
		return regionState{Status: status, AlertStatuses: []string{status}}
	}
	up, slow, down := region("up"), region("degraded"), region("down")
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
		{"one of three slow", "up", 0, slow, on(reporting, up, up), "up", 0},
		{"two of three slow", "up", 0, slow, on(reporting, slow, up), "degraded", 1},
		{"slow with quorum 1", "up", 1, slow, on(reporting, up, up), "degraded", 1},
		{"one down and one slow", "up", 0, down, on(reporting, slow, up), "disrupted", 1},
		{"two down and one slow", "degraded", 0, down, on(reporting, down, slow), "down", 1},
		{"slow before the others report", "unknown", 0, slow, on(pending, none, none), "up", 0},
		{"others silent, slow", "up", 0, slow, on(silent, up, up), "degraded", 1},
		{"degraded, slow region silent", "degraded", 0, up, on(silent, slow, up), "up", 1},
		{"degraded, slow regions pending", "degraded", 0, up, on(pending, slow, slow), "degraded", 0},
		{"outage, now slow", "down", 0, slow, on(reporting, slow, up), "degraded", 1},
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
			out := checker.Outcome{Success: tc.cur.Status != "down", Degraded: tc.cur.Status == "degraded", CheckedAt: time.Now()}
			sent := ""
			if isUnhealthy(tc.prev) {
				sent = tc.prev
			}
			n, evs := next(state{Status: tc.prev, Triggered: []string{sent}}, tc.cur, tc.others, out, spec)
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
