package agent_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"connectrpc.com/validate"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/regionstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/result"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	"github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/agent"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/auth"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/scheduler"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1/agentv1connect"
)

const (
	euToken     = "eu-0123456789abcdef0123456789abcdef"
	usToken     = "us-0123456789abcdef0123456789abcdef"
	regionsYAML = `
regions:
  - { key: eu, token: ` + euToken + ` }
  - { key: us, token: ` + usToken + ` }
`
)

type fixture struct {
	db      *db.DB
	secrets *secrets.Store
	regions *regions.Store
	url     string
	// Calls to ReportResult to answer with 503 first.
	unavailable atomic.Int32
	// The status to answer every call with, if set.
	broken atomic.Int32
}

func newFixture(t *testing.T, yaml string) *fixture {
	t.Helper()
	d := testdb.New(t)
	cfg, err := config.Parse([]byte(regionsYAML + yaml))
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.SyncConfig(context.Background(), d, cfg, 0, "test"); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.New(d, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{db: d, secrets: sec, regions: regions.New(d, cfg.Regions)}
	mux := http.NewServeMux()
	mux.Handle(agentv1connect.NewAgentServiceHandler(
		&agent.Service{DB: d, Recorder: &scheduler.Recorder{DB: d}, Secrets: sec, Network: cfg.Server.Network, Version: "v1"},
		connect.WithInterceptors(auth.NewRegionInterceptor(f.regions), validate.NewInterceptor()),
	))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := f.broken.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/ReportResult") && f.unavailable.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fixture) client(token string) agentv1connect.AgentServiceClient {
	return agentv1connect.NewAgentServiceClient(http.DefaultClient, f.url, connect.WithInterceptors(
		connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
				req.Header().Set("Authorization", "Bearer "+token)
				return next(ctx, req)
			}
		})))
}

func (f *fixture) sync(t *testing.T, token, id, revision string) *agentv1.SyncResponse {
	t.Helper()
	res, err := f.client(token).Sync(context.Background(), connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: id, Revision: revision}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func (f *fixture) results(t *testing.T, key string) []*ent.Result {
	t.Helper()
	rs, err := f.db.Ent.Result.Query().
		Where(result.HasEndpointWith(endpoint.Key(key))).
		Order(result.ByID()).
		All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func specs(res *agentv1.SyncResponse) string {
	var all []string
	for _, a := range res.Assignments {
		all = append(all, string(a.Spec))
	}
	return strings.Join(all, "\n")
}

func TestToken(t *testing.T) {
	f := newFixture(t, "")
	for name, token := range map[string]string{"none": "", "wrong": "x" + euToken} {
		_, err := f.client(token).Sync(context.Background(), connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: "a"}))
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Errorf("%s: %v, want unauthenticated", name, err)
		}
	}
	for token, want := range map[string]string{euToken: "eu", usToken: "us"} {
		if got := f.sync(t, token, "a", "").Region; got != want {
			t.Errorf("region = %q, want %q", got, want)
		}
	}
}

func TestRevokedToken(t *testing.T) {
	f := newFixture(t, "")
	ctx := context.Background()
	token, row, err := f.regions.Issue(ctx, "eu", "agents")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	a := scheduler.NewAgent(f.client(token), "v1")
	go func() { done <- a.Run(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); !a.Synced(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the agent didn't sync")
		}
	}
	f.db.Ent.RegionToken.DeleteOneID(row.ID).ExecX(ctx)
	select {
	case err := <-done:
		if connect.CodeOf(err) != connect.CodeUnauthenticated {
			t.Errorf("the agent stopped with %v, want unauthenticated", err)
		}
	case <-time.After(scheduler.HeartbeatInterval + 2*time.Second):
		t.Error("the agent still runs with a revoked token")
	}

	// Agents exit when their token is refused, so an outage of the database
	// must not look like that.
	token, _, err = f.regions.Issue(ctx, "eu", "agents")
	if err != nil {
		t.Fatal(err)
	}
	f.db.Close()
	if _, err := f.client(token).Sync(ctx, connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: "a"})); connect.CodeOf(err) != connect.CodeUnavailable {
		t.Errorf("without a database: %v, want unavailable", err)
	}
}

func TestSkippedEndpoints(t *testing.T) {
	f := newFixture(t, "")
	ctx := context.Background()
	stored := func(skipped ...*agentv1.SkippedEndpoint) []schema.SkippedEndpoint {
		t.Helper()
		if _, err := f.client(euToken).Sync(ctx, connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: "a", Version: "v0", Skipped: skipped})); err != nil {
			t.Fatal(err)
		}
		w := f.db.Ent.Worker.Query().OnlyX(ctx)
		if w.Version != "v0" {
			t.Errorf("version = %q", w.Version)
		}
		return w.Skipped
	}
	want := []schema.SkippedEndpoint{{Endpoint: "shop/web", Reason: "unknown field"}}
	if got := stored(&agentv1.SkippedEndpoint{Site: "shop", Key: "web", Reason: "unknown field"}); !slices.Equal(got, want) {
		t.Errorf("skipped = %v, want %v", got, want)
	}
	if got := stored(); len(got) != 0 {
		t.Errorf("skipped = %v after the agent was upgraded, want none", got)
	}
	_, err := f.client(euToken).Sync(ctx, connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: "a", Skipped: make([]*agentv1.SkippedEndpoint, 101)}))
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("101 skipped endpoints: %v, want invalid argument", err)
	}
}

func TestSync(t *testing.T) {
	f := newFixture(t, `
endpoints:
  - { key: default, url: "https://a.test", conditions: ["[STATUS] == 200"] }
  - { key: both, url: "https://b.test/?t=${secret:TOKEN}", conditions: ["[STATUS] == 200"], regions: [home, eu] }
  - { key: missing, url: "https://c.test/${secret:NOPE}", conditions: ["[STATUS] == 200"], regions: [eu] }
  - { key: us, url: "https://d.test", conditions: ["[STATUS] == 200"], regions: [us] }
  - { key: paused, url: "https://e.test", conditions: ["[STATUS] == 200"], regions: [eu], paused: true }
`)
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "", "TOKEN", "first"); err != nil {
		t.Fatal(err)
	}

	res := f.sync(t, euToken, "a", "")
	if len(res.Assignments) != 2 || !strings.Contains(specs(res), `"both"`) || !strings.Contains(specs(res), `"missing"`) {
		t.Fatalf("eu is assigned %s, want both and missing", specs(res))
	}
	if strings.Contains(specs(res), "first") {
		t.Error("the spec holds the secret's value")
	}
	for _, a := range res.Assignments {
		if a.Restricted {
			t.Errorf("%s is restricted without restricted network mode", a.Spec)
		}
		if strings.Contains(string(a.Spec), `"both"`) {
			if a.Secrets["TOKEN"] != "first" || a.SecretsError != "" {
				t.Errorf("both has secrets %v, error %q", a.Secrets, a.SecretsError)
			}
		} else if a.SecretsError == "" {
			t.Error("missing has no secrets error")
		}
	}

	if again := f.sync(t, euToken, "a", res.Revision); !again.Unchanged || len(again.Assignments) != 0 || again.Revision != res.Revision {
		t.Errorf("second sync = %v, want unchanged", again)
	}
	revision := res.Revision
	changed := func(what string) *agentv1.SyncResponse {
		t.Helper()
		res := f.sync(t, euToken, "a", revision)
		if res.Unchanged || res.Revision == revision {
			t.Errorf("%s left the revision unchanged", what)
		}
		revision = res.Revision
		return res
	}
	if err := f.secrets.Set(ctx, "", "TOKEN", "second"); err != nil {
		t.Fatal(err)
	}
	changed("a new value of a secret")
	if err := f.secrets.Set(ctx, "", "NOPE", "exists now"); err != nil {
		t.Fatal(err)
	}
	for _, a := range changed("a new secret").Assignments {
		if a.SecretsError != "" {
			t.Errorf("%s still has the error %q", a.Spec, a.SecretsError)
		}
	}
	if err := f.db.Ent.Endpoint.Update().Where(endpoint.Key("both")).SetPaused(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got := specs(changed("pausing an endpoint")); strings.Contains(got, `"both"`) {
		t.Errorf("a paused endpoint is still assigned: %s", got)
	}
	if err := f.db.Ent.Endpoint.Update().Where(endpoint.Key("us")).SetPaused(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.sync(t, euToken, "a", revision); !got.Unchanged {
		t.Error("a change to an endpoint of another region changed the revision")
	}
}

// While argus is upgraded before its agents, they refuse endpoints with settings
// they don't know. A new setting therefore has to be absent from the JSON of
// endpoints that don't use it (omitempty, and no default), or every older agent
// stops all its checks. If this test fails, change the setting and not the test.
func TestSpecForOlderAgents(t *testing.T) {
	f := newFixture(t, `
alertTargets: [{ key: hook, type: webhook, url: "https://hook.test" }]
endpoints:
  - key: web
    name: Web
    description: The website
    links: [{ name: Runbook, url: "https://wiki.test" }]
    url: https://a.test
    client: { proxy: "http://proxy.test" }
    conditions: ["[STATUS] == 200"]
    regions: [eu]
    alerts: [{ target: hook }]
  - { key: name, url: "dns://1.1.1.1", dns: { name: a.test }, conditions: ["[DNS_RCODE] == NOERROR"], regions: [eu] }
`)
	want := `{"key":"web","name":"","type":"http","url":"https://a.test","interval":"1m0s","timeout":"10s","method":"GET","client":{"proxy":"http://proxy.test"},"conditions":["[STATUS] == 200"],"failureThreshold":1,"successThreshold":1,"regions":["eu"]}
{"key":"name","name":"","type":"dns","url":"dns://1.1.1.1","interval":"1m0s","timeout":"10s","dns":{"name":"a.test","type":""},"conditions":["[DNS_RCODE] == NOERROR"],"failureThreshold":1,"successThreshold":1,"regions":["eu"]}`
	if got := specs(f.sync(t, euToken, "a", "")); got != want {
		t.Errorf("agents receive\n%s\nwant\n%s", got, want)
	}
}

// Agents of a region divide its endpoints, whichever workers and agents of
// other regions are live, and take over from one that leaves.
func TestShares(t *testing.T) {
	var yaml strings.Builder
	yaml.WriteString("endpoints:\n")
	for _, k := range strings.Split("abcdefghijklmnopqrst", "") {
		yaml.WriteString("  - { key: " + k + ", url: 'https://a.test', conditions: ['[STATUS] == 200'], regions: [home, eu, us] }\n")
	}
	f := newFixture(t, yaml.String())
	ctx := context.Background()
	if _, err := scheduler.Claim(ctx, f.db, scheduler.Member{ID: "worker", Region: config.HomeRegion}); err != nil {
		t.Fatal(err)
	}
	f.sync(t, usToken, "a", "")

	if n := len(f.sync(t, euToken, "a", "").Assignments); n != 20 {
		t.Errorf("the only eu agent has %d endpoints, want 20", n)
	}
	b := f.sync(t, euToken, "b", "")
	a := f.sync(t, euToken, "a", "")
	if len(a.Assignments) == 0 || len(b.Assignments) == 0 || len(a.Assignments)+len(b.Assignments) != 20 {
		t.Errorf("two eu agents have %d and %d endpoints, want all 20 between them", len(a.Assignments), len(b.Assignments))
	}

	if _, err := f.client(usToken).Leave(ctx, connect.NewRequest(&agentv1.LeaveRequest{AgentId: "b"})); err != nil {
		t.Fatal(err)
	}
	if n := len(f.sync(t, euToken, "a", "").Assignments); n != len(a.Assignments) {
		t.Errorf("an agent in us made one in eu leave")
	}
	if _, err := f.client(euToken).Leave(ctx, connect.NewRequest(&agentv1.LeaveRequest{AgentId: "b"})); err != nil {
		t.Fatal(err)
	}
	if n := len(f.sync(t, euToken, "a", "").Assignments); n != 20 {
		t.Errorf("after the other left, the eu agent has %d endpoints, want 20", n)
	}
	share, err := scheduler.Claim(ctx, f.db, scheduler.Member{ID: "worker", Region: config.HomeRegion})
	if err != nil || share.LiveWorkers != 1 {
		t.Fatalf("%d live workers, %v, want 1", share.LiveWorkers, err)
	}
	if home, err := share.Load(ctx, f.db); err != nil || len(home) != 20 {
		t.Errorf("the worker has %d endpoints, %v, want 20", len(home), err)
	}
}

func TestReportResult(t *testing.T) {
	f := newFixture(t, `
endpoints:
  - { key: web, url: "https://a.test", interval: 1m, conditions: ["[STATUS] == 200"], regions: [home, eu] }
  - { key: held, url: "https://a.test", interval: 1m, conditions: ["[STATUS] == 200"], regions: [eu], paused: true }
  - { key: missed, url: "https://a.test", interval: 1m, conditions: ["[STATUS] == 200"], regions: [eu] }
`)
	ctx := context.Background()
	now := time.Now()
	report := func(token, key string, at time.Time, slotOffset int64) (bool, error) {
		spec := &config.Endpoint{Key: key, Interval: config.Duration(time.Minute)}
		res, err := f.client(token).ReportResult(ctx, connect.NewRequest(&agentv1.ReportResultRequest{
			Key: key, Slot: scheduler.SlotAt(spec, at) + slotOffset, CheckedAt: timestamppb.New(at),
			ResponseTime: durationpb.New(120 * time.Millisecond), Error: "timeout",
			Conditions: []*agentv1.ConditionResult{{Condition: "[STATUS] == 200"}}, SentAt: timestamppb.Now(),
		}))
		if err != nil {
			return false, err
		}
		return res.Msg.Stored, nil
	}

	for _, tc := range []struct {
		name, token, key string
		at               time.Time
		slotOffset       int64
		want             bool
	}{
		{"first", euToken, "web", now, 0, true},
		{"same slot", euToken, "web", now, 0, false},
		{"region that doesn't check it", usToken, "web", now, 0, false},
		{"unknown endpoint", euToken, "nope", now, 0, false},
		{"paused endpoint", euToken, "held", now, 0, false},
		{"slot of another interval", euToken, "web", now, 5, false},
		{"just before its slot", euToken, "web", now, 1, true},
		{"late", euToken, "missed", now.Add(-59 * time.Minute), 0, true},
		{"late, same slot", euToken, "missed", now.Add(-59 * time.Minute), 0, false},
	} {
		if got, err := report(tc.token, tc.key, tc.at, tc.slotOffset); err != nil || got != tc.want {
			t.Errorf("%s: stored = %v, %v, want %v", tc.name, got, err, tc.want)
		}
	}
	for name, at := range map[string]time.Time{"in the future": now.Add(time.Minute), "too long ago": now.Add(-61 * time.Minute), "never": {}} {
		if _, err := report(euToken, "web", at, 0); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("checked %s: %v, want invalid argument", name, err)
		}
	}
	if f.db.Ent.RegionState.Query().Where(regionstate.HasEndpointWith(endpoint.Key("missed"))).ExistX(ctx) {
		t.Error("the late result changed the region's state")
	}

	valid := func() *agentv1.ReportResultRequest {
		at := time.Now()
		return &agentv1.ReportResultRequest{
			Key: "web", Slot: scheduler.SlotAt(&config.Endpoint{Key: "web", Interval: config.Duration(time.Minute)}, at) - 1,
			CheckedAt: timestamppb.New(at), Success: true, ResponseTime: durationpb.New(time.Millisecond),
			Conditions: []*agentv1.ConditionResult{{Condition: "[STATUS] == 200", Success: true}}, SentAt: timestamppb.New(at),
		}
	}
	for name, change := range map[string]func(*agentv1.ReportResultRequest){
		"no checked_at":                   func(r *agentv1.ReportResultRequest) { r.CheckedAt = nil },
		"no sent_at":                      func(r *agentv1.ReportResultRequest) { r.SentAt = nil },
		"no response time":                func(r *agentv1.ReportResultRequest) { r.ResponseTime = nil },
		"negative response time":          func(r *agentv1.ReportResultRequest) { r.ResponseTime = durationpb.New(-time.Second) },
		"response time before checked_at": func(r *agentv1.ReportResultRequest) { r.ResponseTime = durationpb.New(time.Hour) },
		"degraded failure":                func(r *agentv1.ReportResultRequest) { r.Success, r.Degraded = false, true },
		"long error":                      func(r *agentv1.ReportResultRequest) { r.Error = strings.Repeat("x", 1001) },
		"too many failed conditions":      func(r *agentv1.ReportResultRequest) { r.FailedConditions = []string{"a", "b"} },
	} {
		r := valid()
		change(r)
		if _, err := f.client(euToken).ReportResult(ctx, connect.NewRequest(r)); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
	for name, conditions := range map[string][]*agentv1.ConditionResult{
		"other condition":  {{Condition: "[STATUS] == 201", Success: true}},
		"extra conditions": {{Condition: "[STATUS] == 200", Success: true}, {Condition: "[STATUS] == 200", Success: true}},
	} {
		r := valid()
		r.Conditions = conditions
		if res, err := f.client(euToken).ReportResult(ctx, connect.NewRequest(r)); err != nil || res.Msg.Stored {
			t.Errorf("%s: %v, %v, want it not stored", name, res, err)
		}
	}
	if res, err := f.client(euToken).ReportResult(ctx, connect.NewRequest(valid())); err != nil || !res.Msg.Stored {
		t.Errorf("valid result: %v, %v, want it stored", res, err)
	}

	rs := f.results(t, "web")
	if len(rs) != 3 {
		t.Fatalf("got %d results, want 3", len(rs))
	}
	r := rs[0]
	if r.Region != "eu" || r.Success || r.Error != "timeout" || r.ResponseTimeMs != 120 || len(r.Conditions) != 1 || r.CheckedAt.UnixMilli() != now.UnixMilli() {
		t.Errorf("stored result = %+v", r)
	}
}

// TestAgent runs an agent of an older version next to results from home.
func TestAgent(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer hunter2-hunter2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("{\"token\": \"hunter2-hunter2\", \"bad\": \"\xff\"}"))
	}))
	defer target.Close()
	auth := `headers: { Authorization: "Bearer ${secret:TOKEN}" }, interval: 1m`
	f := newFixture(t, `
server: { network: { restricted: true } }
endpoints:
  - { key: up, url: "`+target.URL+`", `+auth+`, regions: [home, eu], conditions: ["[STATUS] == 200", "[BODY].token == ${secret:TOKEN}"] }
  - { key: failing, url: "`+target.URL+`", `+auth+`, regions: [home, eu], conditions: ["[BODY] == other"] }
  - { key: refused, url: "`+target.URL+`", `+auth+`, regions: [eu], conditions: ["[STATUS] == 200"] }
  - { key: unresolved, url: "`+target.URL+`/${secret:NOPE}", interval: 1m, regions: [eu], conditions: ["[STATUS] == 200"] }
`)
	ctx := context.Background()
	if err := f.secrets.Set(ctx, "", "TOKEN", "hunter2-hunter2"); err != nil {
		t.Fatal(err)
	}
	// As the admin API would have created it, in the top level's scope.
	if err := f.db.Ent.Endpoint.Update().Where(endpoint.Key("refused")).SetSource(endpoint.SourceAPI).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	rec := &scheduler.Recorder{DB: f.db}
	for _, key := range []string{"up", "failing"} {
		id := f.db.Ent.Endpoint.Query().Where(endpoint.Key(key)).OnlyIDX(ctx)
		spec := &config.Endpoint{Key: key, Interval: config.Duration(time.Minute), Regions: []string{"home", "eu"}, FailureThreshold: 1, SuccessThreshold: 1}
		if _, err := rec.Record(ctx, id, spec, config.HomeRegion, scheduler.SlotAt(spec, time.Now()), checker.Outcome{CheckedAt: time.Now(), Success: true}); err != nil {
			t.Fatal(err)
		}
	}
	f.unavailable.Store(1)

	a := scheduler.NewAgent(f.client(euToken), "v0")
	actx, cancel := context.WithCancel(ctx)
	done := make(chan error)
	go func() { done <- a.Run(actx) }()
	deadline := time.Now().Add(8 * time.Second)
	for f.db.Ent.RegionState.Query().Where(regionstate.Region("eu")).CountX(ctx) < 4 {
		if time.Now().After(deadline) {
			t.Fatal("the agent's results weren't stored")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !a.Synced() {
		t.Error("agent isn't synced")
	}
	if n := f.db.Ent.Worker.Query().CountX(ctx); n != 1 {
		t.Errorf("%d workers are registered, want the agent", n)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("agent: %v", err)
	}
	if n := f.db.Ent.Worker.Query().CountX(ctx); n != 0 {
		t.Errorf("%d workers are registered after the agent left", n)
	}

	for key, want := range map[string]struct {
		success bool
		status  endpointstate.Status
		err     string
	}{
		"up":         {true, endpointstate.StatusUp, ""},
		"failing":    {false, endpointstate.StatusDisrupted, ""},
		"refused":    {false, endpointstate.StatusDown, "address not allowed"},
		"unresolved": {false, endpointstate.StatusDown, "${secret:NOPE}"},
	} {
		rs := f.results(t, key)
		i := slices.IndexFunc(rs, func(r *ent.Result) bool { return r.Region == "eu" })
		if i < 0 {
			t.Errorf("%s has no result from eu", key)
			continue
		}
		if r := rs[i]; r.Success != want.success || !strings.Contains(r.Error, want.err) || strings.Contains(r.Error, "hunter2") {
			t.Errorf("%s: success %v, error %q, want %v and %q", key, r.Success, r.Error, want.success, want.err)
		}
		st := f.db.Ent.EndpointState.Query().Where(endpointstate.HasEndpointWith(endpoint.Key(key))).OnlyX(ctx)
		if st.Status != want.status {
			t.Errorf("%s is %s, want %s", key, st.Status, want.status)
		}
	}
}

// TestAgentOutage has argus unreachable for longer than an endpoint's interval.
// TestDelayedResult reports a failure long after its check, but before the next.
func TestDelayedResult(t *testing.T) {
	f := newFixture(t, `
endpoints: [{ key: web, url: "https://a.test", interval: 8760h, conditions: ["[STATUS] == 200"], regions: [eu] }]
`)
	ctx := context.Background()
	at := time.Now().Add(-45 * time.Minute)
	slot := scheduler.SlotAt(&config.Endpoint{Key: "web", Interval: config.Duration(8760 * time.Hour)}, at)
	res, err := f.client(euToken).ReportResult(ctx, connect.NewRequest(&agentv1.ReportResultRequest{
		Key: "web", Slot: slot, CheckedAt: timestamppb.New(at), ResponseTime: durationpb.New(time.Second), Error: "timeout",
		Conditions: []*agentv1.ConditionResult{{Condition: "[STATUS] == 200"}}, SentAt: timestamppb.Now(),
	}))
	if err != nil || !res.Msg.Stored {
		t.Fatalf("report = %v, %v", res, err)
	}
	if st := f.db.Ent.EndpointState.Query().OnlyX(ctx); st.Status != endpointstate.StatusDown {
		t.Errorf("the endpoint is %s, want down", st.Status)
	}
}

func TestAgentOutage(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer target.Close()
	f := newFixture(t, `
endpoints: [{ key: web, url: "`+target.URL+`", interval: 1s, regions: [eu], conditions: ["[STATUS] == 200"] }]
`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- scheduler.NewAgent(f.client(euToken), "v1").Run(ctx) }()
	stored := func(atLeast int) []*ent.Result {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			if rs := f.results(t, "web"); len(rs) >= atLeast {
				return rs
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d results are stored, want %d", len(f.results(t, "web")), atLeast)
			}
		}
	}
	before := len(stored(1))
	for _, status := range []int32{http.StatusServiceUnavailable, http.StatusInternalServerError, http.StatusNotFound} {
		f.broken.Store(status)
		time.Sleep(1500 * time.Millisecond)
	}
	f.broken.Store(0)
	results := stored(before + 6)
	cancel()
	stopped := time.Now()
	if err := <-done; err != nil {
		t.Errorf("agent: %v", err)
	}
	if took := time.Since(stopped); took > 3*time.Second {
		t.Errorf("stopping took %s with only short checks", took)
	}
	slices.SortFunc(results, func(a, b *ent.Result) int { return int(a.Slot - b.Slot) })
	for i, r := range results[1:] {
		if r.Slot != results[i].Slot+1 {
			t.Errorf("no result for the slots between %d and %d", results[i].Slot, r.Slot)
		}
	}
}

func TestAgentID(t *testing.T) {
	f := newFixture(t, "")
	for name, id := range map[string]string{"empty": "", "long": strings.Repeat("a", 65)} {
		if _, err := f.client(euToken).Sync(context.Background(), connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.Now(), AgentId: id})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v, want invalid argument", name, err)
		}
	}
}

func TestAgentClock(t *testing.T) {
	f := newFixture(t, "")
	ctx := context.Background()
	for off, want := range map[time.Duration]connect.Code{-time.Minute: connect.CodeFailedPrecondition, time.Minute: connect.CodeFailedPrecondition, -5 * time.Second: 0} {
		id := "clock" + off.String()
		_, err := f.client(euToken).Sync(ctx, connect.NewRequest(&agentv1.SyncRequest{SentAt: timestamppb.New(time.Now().Add(off)), AgentId: id}))
		if got := codeOf(err); got != want {
			t.Errorf("sync with a clock that's %s off: %v, want code %v", off, err, want)
		}
		if connected := f.db.Ent.Worker.Query().Where(worker.ID("eu/" + id)).ExistX(ctx); connected != (want == 0) {
			t.Errorf("an agent whose clock is %s off counts as connected: %v", off, connected)
		}
		_, err = f.client(euToken).ReportResult(ctx, connect.NewRequest(&agentv1.ReportResultRequest{
			Key: "nope", CheckedAt: timestamppb.Now(), ResponseTime: durationpb.New(0), SentAt: timestamppb.New(time.Now().Add(off)),
		}))
		if got := codeOf(err); got != want {
			t.Errorf("result with a clock that's %s off: %v, want code %v", off, err, want)
		}
	}
	if _, err := f.client(euToken).Sync(ctx, connect.NewRequest(&agentv1.SyncRequest{AgentId: "a"})); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("sync without a time: %v, want invalid argument", err)
	}
}

func codeOf(err error) connect.Code {
	if err == nil {
		return 0
	}
	return connect.CodeOf(err)
}

func TestAgentStopsWithoutValidToken(t *testing.T) {
	f := newFixture(t, "")
	err := scheduler.NewAgent(f.client("wrong"), "v1").Run(context.Background())
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeUnauthenticated {
		t.Errorf("run = %v, want unauthenticated", err)
	}
}
