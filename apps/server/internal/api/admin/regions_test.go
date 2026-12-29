package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/checktemplate"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/admin"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/auth"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/users"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1/adminv1connect"
)

func TestRegionsMustExist(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	d.Ent.Region.Create().SetKey("asia").ExecX(ctx)
	s := &admin.Service{DB: d, Regions: regions.New(d, []config.Region{{Key: "eu"}})}
	for region, want := range map[string]connect.Code{"home": 0, "eu": 0, "asia": 0, "us": connect.CodeInvalidArgument} {
		conditions := []string{"[STATUS] == 200"}
		_, err := s.PutEndpoint(ctx, connect.NewRequest(&adminv1.PutEndpointRequest{Endpoint: &adminv1.Endpoint{
			Key: "web", Url: "https://web.test", Conditions: conditions, Regions: []string{region},
		}}))
		if code(err) != want {
			t.Errorf("endpoint in %s: %v, want code %v", region, err, want)
		}
		if err == nil {
			if row := s.DB.Ent.Endpoint.Query().OnlyX(ctx); !slices.Equal(row.Regions, []string{region}) {
				t.Errorf("endpoint in %s is stored with regions %v", region, row.Regions)
			}
		}
		_, err = s.PutCheckTemplate(ctx, connect.NewRequest(&adminv1.PutCheckTemplateRequest{Template: &adminv1.CheckTemplate{
			Key: "web", Endpoint: &adminv1.Endpoint{Type: "http", Conditions: conditions, Regions: []string{region}},
		}}))
		if code(err) != want {
			t.Errorf("template in %s: %v, want code %v", region, err, want)
		}
	}
}

func TestRegionService(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	svc := &admin.Service{DB: d, Regions: regions.New(d, []config.Region{{Key: "eu", Token: "0123456789abcdef0123456789abcdef"}, {Key: "us"}})}
	mux := http.NewServeMux()
	mux.Handle(adminv1connect.NewRegionServiceHandler(admin.RegionService{Service: svc},
		connect.WithInterceptors(auth.NewAdminInterceptor([]string{key}, nil, users.Editor), admin.AuditInterceptor(d.Ent))))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := adminv1connect.NewRegionServiceClient(http.DefaultClient, srv.URL, bearer(key))

	put := func(key string, createOnly bool) error {
		_, err := c.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: key, CreateOnly: createOnly}))
		return err
	}
	remove := func(key string) error {
		_, err := c.DeleteRegion(ctx, connect.NewRequest(&adminv1.DeleteRegionRequest{Key: key}))
		return err
	}
	issue := func(region, name string) (*adminv1.CreateRegionTokenResponse, error) {
		res, err := c.CreateRegionToken(ctx, connect.NewRequest(&adminv1.CreateRegionTokenRequest{Region: region, Name: name}))
		if err != nil {
			return nil, err
		}
		return res.Msg, nil
	}
	list := func() map[string]*adminv1.Region {
		t.Helper()
		res, err := c.ListRegions(ctx, connect.NewRequest(&adminv1.ListRegionsRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]*adminv1.Region{}
		for _, r := range res.Msg.Regions {
			out[r.Key] = r
		}
		return out
	}

	for _, tc := range []struct {
		name string
		err  error
		want connect.Code
	}{
		{"create", put("asia", true), 0},
		{"create again", put("asia", true), connect.CodeAlreadyExists},
		{"put again", put("asia", false), 0},
		{"put home", put("home", false), connect.CodeInvalidArgument},
		{"put an invalid key", put("Asia", false), connect.CodeInvalidArgument},
		{"put a declared region", put("eu", false), connect.CodeFailedPrecondition},
		{"delete a declared region", remove("us"), connect.CodeFailedPrecondition},
		{"delete a missing region", remove("nope"), 0},
	} {
		if code(tc.err) != tc.want {
			t.Errorf("%s: %v, want code %v", tc.name, tc.err, tc.want)
		}
	}
	for name, want := range map[string]connect.Code{"": connect.CodeInvalidArgument, " ": connect.CodeInvalidArgument, strings.Repeat("é", 81): connect.CodeInvalidArgument, strings.Repeat("é", 80): 0} {
		if _, err := issue("us", name); code(err) != want {
			t.Errorf("token named %q: %v, want code %v", name, err, want)
		}
	}
	if _, err := issue("nope", "a"); code(err) != connect.CodeNotFound {
		t.Errorf("token for a missing region: %v, want not found", err)
	}

	first, err := issue("asia", " first ")
	if err != nil {
		t.Fatal(err)
	}
	second, err := issue("asia", "second")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{first.Secret, second.Secret} {
		if region, err := svc.Regions.Authenticate(ctx, token); region != "asia" || err != nil {
			t.Errorf("the token is for %q, %v, want asia", region, err)
		}
	}
	d.Ent.Worker.Create().SetID("asia/a").SetRegion("asia").SetHostname("tokyo-1").SetVersion("v1").
		SetSkipped([]schema.SkippedEndpoint{{Endpoint: "shop/web", Reason: "unknown field"}}).
		SetStartedAt(time.Now()).SetLastHeartbeat(time.Now()).ExecX(ctx)
	d.Ent.Worker.Create().SetID("asia/gone").SetRegion("asia").SetHostname("tokyo-0").
		SetStartedAt(time.Now()).SetLastHeartbeat(time.Now().Add(-time.Minute)).ExecX(ctx)

	got := list()
	if len(got) != 3 || got["eu"].Source != adminv1.Source_SOURCE_CONFIG || !got["eu"].ConfigToken || got["us"].ConfigToken || len(got["us"].Tokens) != 1 || got["asia"].Source != adminv1.Source_SOURCE_API {
		t.Errorf("regions = %v", got)
	}
	asia := got["asia"]
	if len(asia.Tokens) != 2 || asia.Tokens[0].Name != "first" || !strings.HasPrefix(first.Secret, asia.Tokens[0].Prefix) || asia.Tokens[0].LastUsedAt == nil {
		t.Errorf("tokens of asia = %v", asia.Tokens)
	}
	if len(asia.Agents) != 1 || asia.Agents[0].Hostname != "tokyo-1" || asia.Agents[0].Version != "v1" || len(asia.Agents[0].Unchecked) != 1 || asia.Agents[0].Unchecked[0].Endpoint != "shop/web" {
		t.Errorf("agents of asia = %v", asia.Agents)
	}

	if _, err := c.DeleteRegionToken(ctx, connect.NewRequest(&adminv1.DeleteRegionTokenRequest{Id: first.Token.Id})); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Regions.Authenticate(ctx, first.Secret); err == nil {
		t.Error("the revoked token still works")
	}
	if _, err := svc.Regions.Authenticate(ctx, second.Secret); err != nil {
		t.Errorf("revoking the first token also revoked the second: %v", err)
	}

	spec, _ := json.Marshal(config.Endpoint{Regions: []string{"home", "asia"}})
	ep := d.Ent.Endpoint.Create().SetSite("shop").SetKey("web").SetName("web").SetType("http").SetIntervalSeconds(60).SetSpec(spec).SetRegions([]string{"home", "asia"}).SaveX(ctx)
	template := d.Ent.CheckTemplate.Create().SetKey("site").SetName("site").SetSpec(spec).SaveX(ctx)
	if err := remove("asia"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "endpoint shop/web, check template site") {
		t.Errorf("delete a region in use: %v", err)
	}
	d.Ent.Endpoint.DeleteOne(ep).ExecX(ctx)
	if err := remove("asia"); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("delete a region that a template uses: %v", err)
	}
	d.Ent.CheckTemplate.DeleteOne(template).ExecX(ctx)
	if err := remove("asia"); err != nil {
		t.Fatal(err)
	}
	if _, ok := list()["asia"]; ok {
		t.Error("asia is still listed")
	}
	if _, err := svc.Regions.Authenticate(ctx, second.Secret); err == nil {
		t.Error("a deleted region's token still works")
	}
	if err := put("asia", true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Regions.Authenticate(ctx, second.Secret); err == nil {
		t.Error("a deleted region's token works again after the region is recreated")
	}

	var log []string
	for _, e := range d.Ent.AuditEntry.Query().AllX(ctx) {
		log = append(log, e.Action+" "+e.Kind+" "+e.Name)
		if raw, _ := json.Marshal(e); strings.Contains(string(raw), second.Secret[len(second.Token.Prefix):]) {
			t.Errorf("the audit log holds a token: %s", raw)
		}
	}
	for _, want := range []string{"create region ", "create region_token asia/first", "delete region_token asia/first", "delete region "} {
		if !slices.Contains(log, want) {
			t.Errorf("the audit log is %q, want %q in it", log, want)
		}
	}
}

// TestRegionCreatedAfterRemovalFromConfig creates regions whose tokens are left
// from when the config file declared them.
func TestRegionCreatedAfterRemovalFromConfig(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	for _, createOnly := range []bool{true, false} {
		key := fmt.Sprintf("eu-%t", createOnly)
		old, _, err := regions.New(d, []config.Region{{Key: key}}).Issue(ctx, key, "agents")
		if err != nil {
			t.Fatal(err)
		}
		s := admin.RegionService{Service: &admin.Service{DB: d, Regions: regions.New(d, nil)}}
		put := func(createOnly bool) {
			t.Helper()
			if _, err := s.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: key, CreateOnly: createOnly})); err != nil {
				t.Fatal(err)
			}
		}
		put(createOnly)
		if _, err := s.Regions.Authenticate(ctx, old); !errors.Is(err, regions.ErrInvalidToken) {
			t.Errorf("create only %t: the old token gives %v, want an invalid token", createOnly, err)
		}

		issued, _, err := s.Regions.Issue(ctx, key, "agents")
		if err != nil {
			t.Fatal(err)
		}
		put(false)
		if _, err := s.Regions.Authenticate(ctx, issued); err != nil {
			t.Errorf("create only %t: changing the region revoked its token: %v", createOnly, err)
		}
	}
}

func TestRegionAlertTargets(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	for ref, on := range map[string]string{"ops": "", "own": "shop"} {
		d.Ent.AlertTarget.Create().SetKey(ref).SetSite(on).SetSpec([]byte("{}")).ExecX(ctx)
	}
	s := admin.RegionService{Service: &admin.Service{DB: d, Regions: regions.New(d, []config.Region{{Key: "us", AlertTargets: []string{"ops"}}})}}
	put := func(targets ...string) error {
		_, err := s.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: "eu", AlertTargets: targets}))
		return err
	}
	stored := func() map[string]string {
		t.Helper()
		res, err := s.ListRegions(ctx, connect.NewRequest(&adminv1.ListRegionsRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, r := range res.Msg.Regions {
			out[r.Key] = strings.Join(r.AlertTargets, " ")
		}
		return out
	}
	if err := put("ops"); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"nope", "own", "shop/own", ""} {
		if err := put("ops", target); code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "unknown alert target") {
			t.Errorf("alert target %q: %v, want invalid argument", target, err)
		}
	}
	if got := stored(); got["eu"] != "ops" || got["us"] != "ops" {
		t.Errorf("alert targets = %v", got)
	}
	if err := put(); err != nil {
		t.Fatal(err)
	}
	if got := stored(); got["eu"] != "" {
		t.Errorf("alert targets after removing them = %v", got)
	}
}

// whileOpen calls run while tx is open, and returns its error once tx is
// committed.
func whileOpen(t *testing.T, tx *ent.Tx, run func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		t.Errorf("didn't wait: %v", err)
		done <- err
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return <-done
}

// TestRegionDeletedDuringSave has a region deleted while an endpoint or
// template that names it is saved, in either order.
func TestRegionDeletedDuringSave(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	s := &admin.Service{DB: d, Regions: regions.New(d, nil)}
	conditions := []string{"[STATUS] == 200"}
	saves := map[string]func() error{
		"endpoint": func() error {
			_, err := s.PutEndpoint(ctx, connect.NewRequest(&adminv1.PutEndpointRequest{Endpoint: &adminv1.Endpoint{
				Key: "web", Url: "https://web.test", Conditions: conditions, Regions: []string{"eu"},
			}}))
			return err
		},
		"template": func() error {
			_, err := s.PutCheckTemplate(ctx, connect.NewRequest(&adminv1.PutCheckTemplateRequest{Template: &adminv1.CheckTemplate{
				Key: "web", Endpoint: &adminv1.Endpoint{Type: "http", Conditions: conditions, Regions: []string{"eu"}},
			}}))
			return err
		},
	}
	begin := func() *ent.Tx {
		tx, err := d.Ent.Tx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}

	for name, save := range saves {
		d.Ent.Region.Create().SetKey("eu").ExecX(ctx)
		tx := begin()
		if err := regions.Delete(ctx, tx, "eu"); err != nil {
			t.Fatal(err)
		}
		if err := whileOpen(t, tx, save); code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "eu") {
			t.Errorf("saving the %s while its region is deleted: %v, want invalid argument", name, err)
		}
	}
	if d.Ent.Endpoint.Query().ExistX(ctx) || d.Ent.CheckTemplate.Query().Where(checktemplate.Key("web")).ExistX(ctx) {
		t.Error("an item is stored with a deleted region")
	}

	d.Ent.Region.Create().SetKey("eu").ExecX(ctx)
	tx := begin()
	if err := s.Regions.Lock(ctx, tx, []string{"home", "eu"}); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(config.Endpoint{Regions: []string{"eu"}})
	tx.Endpoint.Create().SetKey("web").SetName("web").SetType("http").SetIntervalSeconds(60).SetSpec(spec).SetRegions([]string{"eu"}).ExecX(ctx)
	err := whileOpen(t, tx, func() error {
		_, err := admin.RegionService{Service: s}.DeleteRegion(ctx, connect.NewRequest(&adminv1.DeleteRegionRequest{Key: "eu"}))
		return err
	})
	if code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "endpoint web") {
		t.Errorf("deleting the region while an endpoint in it is saved: %v, want failed precondition", err)
	}
	if !d.Ent.Region.Query().ExistX(ctx) {
		t.Error("the region was deleted")
	}
}
