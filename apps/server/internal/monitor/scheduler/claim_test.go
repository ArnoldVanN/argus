package scheduler

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
)

// TestWorkerFollowsConfig checks that a worker applies each change to its
// endpoints at the next tick, and leaves the others running.
func TestWorkerFollowsConfig(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	w := NewWorker(d, &Recorder{DB: d})
	defer func() { cancel(); w.stopChecks(); w.waitForChecks(ctx) }()

	const token = "0123456789abcdef0123456789abcdef"
	tick := func(endpoints string) map[string]*runner {
		t.Helper()
		cfg, err := config.Parse([]byte("regions: [{ key: eu, token: " + token + " }]\nendpoints:\n" + endpoints))
		if err != nil {
			t.Fatal(err)
		}
		if err := jobs.SyncConfig(ctx, d, cfg, 0, "test"); err != nil {
			t.Fatal(err)
		}
		if err := w.tick(ctx); err != nil {
			t.Fatal(err)
		}
		return maps.Clone(w.running)
	}
	const (
		a = "  - { key: a, url: 'tcp://127.0.0.1:1', interval: 1h, conditions: ['[CONNECTED] == false'] }\n"
		b = "  - { key: b, url: 'tcp://127.0.0.1:1', interval: 1h, conditions: ['[CONNECTED] == false'], regions: [home, eu] }\n"
	)
	first := tick(a + b)
	if keys := slices.Sorted(maps.Keys(first)); !slices.Equal(keys, []string{"a", "b"}) {
		t.Fatalf("running %v, want a and b", keys)
	}
	if err := w.tick(ctx); err != nil || w.running["a"] != first["a"] {
		t.Errorf("a tick without a change restarted a: %v", err)
	}

	edited := tick(a + "  - { key: b, url: 'tcp://127.0.0.1:2', interval: 1h, conditions: ['[CONNECTED] == false'] }\n")
	if edited["a"] != first["a"] || edited["b"] == first["b"] {
		t.Error("editing b should restart b alone")
	}
	if moved := tick(a + "  - { key: b, url: 'tcp://127.0.0.1:2', interval: 1h, conditions: ['[CONNECTED] == false'], regions: [eu] }\n"); len(moved) != 1 || moved["a"] != first["a"] {
		t.Errorf("running %v after b moved to another region, want a", slices.Sorted(maps.Keys(moved)))
	}
	if left := tick("  []\n"); len(left) != 0 {
		t.Errorf("running %v after the endpoints were removed", slices.Sorted(maps.Keys(left)))
	}
}

func TestAgentRefusesUnknownSettings(t *testing.T) {
	const spec = `"type":"http","url":"https://a.test","interval":"1m","timeout":"10s","conditions":["[STATUS] == 200"],"failureThreshold":1,"successThreshold":1,"regions":["eu"]`
	res := &agentv1.SyncResponse{}
	for _, s := range []string{
		`{"key":"known",` + spec + `}`,
		`{"key":"new-setting","followRedirects":false,` + spec + `}`,
		`{"key":"new-type",` + spec + `,"type":"smtp"}`,
		`{"key":"new-condition",` + spec + `,"conditions":["[HEADERS].x == 1"]}`,
		`{"key":`,
	} {
		res.Assignments = append(res.Assignments, &agentv1.Assignment{Site: "shop", Spec: []byte(s)})
	}
	tasks, skipped, err := NewAgent(nil, "v1").tasks(res)
	if err != nil {
		t.Fatal(err)
	}
	if keys := slices.Sorted(maps.Keys(tasks)); !slices.Equal(keys, []string{"shop/known"}) {
		t.Errorf("the agent checks %v, want only shop/known", keys)
	}
	if len(skipped) != 4 || skipped[0].Site != "shop" || skipped[0].Key != "new-setting" || !strings.Contains(skipped[0].Reason, "followRedirects") {
		t.Errorf("the agent reports %v as skipped, want the other 4 with their reasons", skipped)
	}
	for range 200 {
		res.Assignments = append(res.Assignments, res.Assignments[1])
	}
	if _, skipped, err = NewAgent(nil, "v1").tasks(res); err != nil || len(skipped) != maxSkipped {
		t.Errorf("the agent reports %d skipped endpoints, %v, want at most %d", len(skipped), err, maxSkipped)
	}
}

// TestWorkerStop checks that a stopping worker gives up its endpoints at once,
// and still stores the result of the check that runs.
func TestWorkerStop(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stopped time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		stopped = time.Now()
		cancel()
		for deadline := time.Now().Add(2 * time.Second); d.Ent.Worker.Query().CountX(context.Background()) > 0; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Error("the worker keeps its endpoints until the check finishes")
				return
			}
		}
	}))
	defer srv.Close()
	cfg, err := config.Parse([]byte(`endpoints:
  - { key: web, url: "` + srv.URL + `", interval: 1h, conditions: ["[STATUS] == 200"] }
  - { key: backup, type: push, interval: 1h, token: 0123456789abcdef0123456789abcdef }
`))
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.SyncConfig(ctx, d, cfg, 0, "test"); err != nil {
		t.Fatal(err)
	}
	if err := NewWorker(d, &Recorder{DB: d}).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(stopped); took >= stopTimeout {
		t.Errorf("stopping took %s with only a short check", took)
	}
	rs := d.Ent.Result.Query().AllX(context.Background())
	if len(rs) != 1 || !rs[0].Success {
		t.Errorf("stored %v, want the result of the check that ran", rs)
	}
}
