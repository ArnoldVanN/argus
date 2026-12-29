package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/ArnoldVanN/argus/apps/server/ent/regionstate"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1/adminv1connect"
)

const (
	adminKey    = "admin-0123456789abcdef0123456789abcdef"
	regionToken = "eu-0123456789abcdef0123456789abcdef"
)

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
	}
}

func responds(url string, status int) func() bool {
	return func() bool {
		res, err := http.Get(url)
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == status
	}
}

// TestAgentCommand runs `argus all` and `argus agent` as main does, with a
// region and token created through the admin API meanwhile.
func TestAgentCommand(t *testing.T) {
	d := testdb.New(t)
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer target.Close()
	path := filepath.Join(t.TempDir(), "argus.yaml")
	yaml := fmt.Sprintf(`
server: { adminApiKeys: [%s] }
`, adminKey)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}

	start := func(command func(context.Context) error) (stop func() error) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- command(ctx) }()
		return func() error { cancel(); return <-done }
	}

	public, ops := freePort(t), freePort(t)
	t.Setenv("ARGUS_DB_DSN", d.DSN)
	t.Setenv("ARGUS_PUBLIC_PORT", public)
	private := freePort(t)
	t.Setenv("ARGUS_PRIVATE_PORT", private)
	t.Setenv("ARGUS_OPS_PORT", ops)
	stopServer := start(func(ctx context.Context) error { return run(ctx, path, false, true, true) })
	eventually(t, "argus serves its public port", responds("http://localhost:"+public+"/", http.StatusNotFound))

	ctx := context.Background()
	withKey, privateURL := connect.WithInterceptors(withToken(adminKey)), "http://localhost:"+private
	regions := adminv1connect.NewRegionServiceClient(http.DefaultClient, privateURL, withKey)
	eventually(t, "the region exists", func() bool {
		_, err := regions.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: "eu"}))
		return err == nil
	})
	issued, err := regions.CreateRegionToken(ctx, connect.NewRequest(&adminv1.CreateRegionTokenRequest{Region: "eu", Name: "agents"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adminv1connect.NewAdminServiceClient(http.DefaultClient, privateURL, withKey).PutEndpoint(ctx, connect.NewRequest(&adminv1.PutEndpointRequest{
		Endpoint: &adminv1.Endpoint{Key: "web", Url: target.URL, Conditions: []string{"[STATUS] == 200"}, Regions: []string{"home", "eu"}},
	})); err != nil {
		t.Fatal(err)
	}

	agentOps := freePort(t)
	t.Setenv("ARGUS_OPS_PORT", agentOps)
	t.Setenv("ARGUS_AGENT_URL", "http://localhost:"+public)
	t.Setenv("ARGUS_AGENT_TOKEN", "wrong")
	if err := runAgent(context.Background()); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Errorf("agent with a wrong token: %v, want unauthenticated", err)
	}

	t.Setenv("ARGUS_AGENT_TOKEN", issued.Msg.Secret)
	stopAgent := start(runAgent)
	eventually(t, "the agent is ready", responds("http://localhost:"+agentOps+"/readyz", http.StatusOK))
	eventually(t, "both regions reported", func() bool {
		return d.Ent.RegionState.Query().Where(regionstate.StatusEQ(regionstate.StatusUp)).CountX(context.Background()) == 2
	})
	if err := stopServer(); err != nil {
		t.Errorf("argus stopped with %v", err)
	}
	if err := stopAgent(); err != nil {
		t.Errorf("the agent stopped with %v", err)
	}
}

func TestAgentSettings(t *testing.T) {
	for _, tc := range []struct{ name, url, token, ops, want string }{
		{"no url", "", regionToken, "", "ARGUS_AGENT_URL"},
		{"url without a scheme", "status.example.com", regionToken, "", "ARGUS_AGENT_URL"},
		{"other scheme", "ftp://status.example.com", regionToken, "", "ARGUS_AGENT_URL"},
		{"no token", "https://status.example.com", "", "", "ARGUS_AGENT_TOKEN"},
		{"bad port", "https://status.example.com", regionToken, "http", "ARGUS_OPS_PORT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ARGUS_AGENT_URL", tc.url)
			t.Setenv("ARGUS_AGENT_TOKEN", tc.token)
			t.Setenv("ARGUS_OPS_PORT", tc.ops)
			if err := runAgent(context.Background()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one about %s", err, tc.want)
			}
		})
	}
}

// TestStopSendsAlerts stops a worker during a check that fails.
func TestStopSendsAlerts(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer target.Close()
	var alerts atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { alerts.Add(1) }))
	defer hook.Close()
	path := filepath.Join(t.TempDir(), "argus.yaml")
	yaml := fmt.Sprintf(`
alertTargets: [{ key: ops, type: webhook, url: "%s" }]
endpoints:
  - { key: web, url: "%s", interval: 1h, conditions: ["[STATUS] == 200"], alerts: [{ target: ops, failureThreshold: 1 }] }
`, hook.URL, target.URL)
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGUS_DB_DSN", d.DSN)
	t.Setenv("ARGUS_OPS_PORT", freePort(t))
	if err := run(ctx, path, false, false, true); err != nil {
		t.Fatal(err)
	}
	if n := alerts.Load(); n != 1 {
		t.Errorf("sent %d alerts before stopping, want 1", n)
	}
}
