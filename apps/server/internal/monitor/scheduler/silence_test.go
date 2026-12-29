package scheduler

import (
	"context"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/events"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

func TestSilence(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg, err := config.Parse([]byte(`
regions: [{ key: eu, token: 0123456789abcdef0123456789abcdef }]
alertTargets: [{ key: hook, type: webhook, url: "https://hook.test" }]
endpoints:
  - { key: web, url: "https://a.test", interval: 1m, timeout: 10s, conditions: ["[STATUS] == 200"], regions: [eu], alerts: [{ target: hook, failureThreshold: 1, successThreshold: 1 }] }
  - { key: slow, url: "https://a.test", interval: 1h, timeout: 10s, conditions: ["[STATUS] == 200"] }
  - { key: cron, type: push, token: 0123456789abcdef, interval: 1m, grace: 10m }
  - { key: new, url: "https://a.test", interval: 1m, conditions: ["[STATUS] == 200"] }
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.SyncConfig(ctx, d, cfg, 0, "test"); err != nil {
		t.Fatal(err)
	}
	specs := map[string]*config.Endpoint{}
	for i, e := range cfg.Endpoints {
		specs[e.Key] = &cfg.Endpoints[i]
	}
	rec := &Recorder{DB: d}
	record := func(key string, at time.Time, success bool) {
		t.Helper()
		spec := specs[key]
		id := d.Ent.Endpoint.Query().Where(endpoint.Key(key)).OnlyIDX(ctx)
		if _, err := rec.Record(ctx, id, spec, spec.CheckRegions()[0], SlotAt(spec, at), checker.Outcome{CheckedAt: at, Success: success, Error: "refused"}); err != nil {
			t.Fatal(err)
		}
	}
	status := func(key string) endpointstate.Status {
		return d.Ent.EndpointState.Query().Where(endpointstate.HasEndpointWith(endpoint.Key(key))).OnlyX(ctx).Status
	}

	start := time.Now().Truncate(time.Second)
	for _, key := range []string{"web", "slow", "cron"} {
		record(key, start, false)
	}
	bus := events.NewBus(d.DSN)
	go bus.Run(ctx)
	updates, _ := bus.Subscribe()

	w := silenceWatch{db: d, started: start}
	tick := func(at time.Duration) {
		t.Helper()
		if err := w.tick(ctx, start.Add(at)); err != nil {
			t.Fatal(err)
		}
	}
	limit := silentAfter(specs["web"])
	tick(limit - time.Second)
	if got := status("web"); got != endpointstate.StatusDown {
		t.Errorf("web is %s before its limit, want down", got)
	}

	w.started = start.Add(time.Minute)
	tick(limit)
	if got := status("web"); got != endpointstate.StatusDown {
		t.Errorf("web is %s while argus just started, want down", got)
	}
	w.started = start

	w.overdue = nil
	tick(limit)
	if got := status("web"); got != endpointstate.StatusDown {
		t.Errorf("web is %s at the first tick after its limit, want down", got)
	}
	// Until the bus listens, an update is lost.
	for deadline := time.Now().Add(5 * time.Second); ; {
		tick(limit)
		var u events.Update
		select {
		case u = <-updates:
		case <-time.After(200 * time.Millisecond):
		}
		if u.Key == "web" {
			if u.Status != "unknown" || u.Checks != 0 || !u.CheckedAt.Equal(start) {
				t.Errorf("update = %+v", u)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no live update for web")
		}
		d.Ent.EndpointState.Update().Where(endpointstate.HasEndpointWith(endpoint.Key("web"))).SetStatus(endpointstate.StatusDown).ExecX(ctx)
	}
	for key, want := range map[string]endpointstate.Status{"web": "unknown", "slow": "down", "cron": "down"} {
		if got := status(key); got != want {
			t.Errorf("%s is %s, want %s", key, got, want)
		}
	}

	// The alert sent before the silence resolves after it.
	record("web", start.Add(time.Hour), true)
	if got := status("web"); got != endpointstate.StatusUp {
		t.Errorf("web is %s after a new result, want up", got)
	}
	if n := d.Ent.Notification.Query().CountX(ctx); n != 2 {
		t.Errorf("%d notifications, want one for the failure and one for the recovery", n)
	}

	record("slow", start.Add(time.Hour), false)
	record("cron", start.Add(3*time.Hour), false)
	paused := start.Add(2 * time.Hour)
	d.Ent.Endpoint.Update().Where(endpoint.Key("web")).SetPaused(true).ExecX(ctx)
	w.overdue = nil
	tick(3 * time.Hour)
	tick(3 * time.Hour)
	if got := status("web"); got != endpointstate.StatusUp {
		t.Errorf("web is %s while paused, want up", got)
	}
	d.Ent.Endpoint.Update().Where(endpoint.Key("web")).SetPaused(false).SetResumedAt(paused.Add(time.Hour)).ExecX(ctx)
	tick(3 * time.Hour)
	tick(3 * time.Hour)
	if got := status("web"); got != endpointstate.StatusUp {
		t.Errorf("web is %s right after it resumed, want up", got)
	}
	d.Ent.Endpoint.Update().Where(endpoint.Key("slow")).SetSpec([]byte(`{"interval":1}`)).ExecX(ctx)
	w.overdue = nil
	tick(4 * time.Hour)
	// Those after it are still marked.
	if err := w.tick(ctx, start.Add(4*time.Hour)); err == nil {
		t.Error("no error for an endpoint whose definition can't be read")
	}
	for key, want := range map[string]endpointstate.Status{"web": "unknown", "slow": "down", "cron": "unknown"} {
		if got := status(key); got != want {
			t.Errorf("%s is %s after hours without a result, want %s", key, got, want)
		}
	}
}
