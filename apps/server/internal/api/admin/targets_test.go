package admin_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/alerttarget"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/admin"
	"github.com/ArnoldVanN/argus/apps/server/internal/audit"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/gitops"
	"github.com/ArnoldVanN/argus/apps/server/internal/gitops/gitopstest"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/jobs"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
)

func TestDeleteAlertTargetInUse(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	s := &admin.Service{DB: d, Regions: regions.New(d, nil)}
	for _, on := range []string{"", "shop"} {
		d.Ent.AlertTarget.Create().SetKey("ops" + on).SetSite(on).SetSource(alerttarget.SourceAPI).SetSpec([]byte("{}")).ExecX(ctx)
	}
	remove := func(site, key string) error {
		_, err := s.DeleteAlertTarget(ctx, connect.NewRequest(&adminv1.DeleteAlertTargetRequest{Site: site, Key: key}))
		return err
	}
	naming := func(target string) []byte {
		spec, _ := json.Marshal(config.Endpoint{Alerts: []config.Alert{{Target: "other"}, {Target: target}}})
		return spec
	}
	web := d.Ent.Endpoint.Create().SetSite("shop").SetKey("web").SetName("web").SetType("http").SetIntervalSeconds(60).SetSpec(naming("ops")).SaveX(ctx)
	template := d.Ent.CheckTemplate.Create().SetKey("http").SetName("http").SetSpec(naming("ops")).SaveX(ctx)
	eu := d.Ent.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).SaveX(ctx)

	for _, step := range []struct {
		uses string
		free func()
	}{
		{"ops is used by endpoint shop/web, check template http, region eu.", func() { d.Ent.Endpoint.UpdateOne(web).SetEnabled(false).ExecX(ctx) }},
		{"ops is used by check template http, region eu.", func() { d.Ent.CheckTemplate.DeleteOne(template).ExecX(ctx) }},
		{"ops is used by region eu.", func() { d.Ent.Region.DeleteOne(eu).ExecX(ctx) }},
	} {
		if err := remove("", "ops"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), step.uses) {
			t.Errorf("delete a target in use: %v, want %q", err, step.uses)
		}
		if !d.Ent.AlertTarget.Query().Where(alerttarget.Key("ops")).ExistX(ctx) {
			t.Fatal("the target in use was deleted")
		}
		step.free()
	}
	if err := remove("", "ops"); err != nil {
		t.Errorf("delete an unused target: %v", err)
	}
	if err := remove("", "ops"); err != nil {
		t.Errorf("delete a missing target: %v", err)
	}

	d.Ent.Endpoint.UpdateOne(web).SetEnabled(true).SetSpec(naming("shop/opsshop")).ExecX(ctx)
	if err := remove("shop", "opsshop"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "endpoint shop/web") {
		t.Errorf("delete a site's target in use: %v", err)
	}
}

func TestDeleteAlertTargetFromEndpoints(t *testing.T) {
	d := testdb.New(t)
	ctx := audit.WithActor(context.Background(), audit.Actor{Kind: audit.ActorUser, ID: "oidc:ed", Name: "Ed"})
	s := &admin.Service{DB: d, Regions: regions.New(d, nil)}
	remove := func(site string) error {
		_, err := s.DeleteAlertTarget(ctx, connect.NewRequest(&adminv1.DeleteAlertTargetRequest{Site: site, Key: "ops", RemoveFromEndpoints: true}))
		return err
	}
	add := func(site, key string, targets ...string) *ent.EndpointCreate {
		e := config.Endpoint{Site: site, Key: key, URL: "https://" + key + ".test"}
		for _, target := range targets {
			e.Alerts = append(e.Alerts, config.Alert{Target: target, FailureThreshold: 3})
		}
		spec, _ := json.Marshal(e)
		return d.Ent.Endpoint.Create().SetSite(site).SetKey(key).SetName(key).SetType("http").SetIntervalSeconds(60).SetSpec(spec).SetSource(endpoint.SourceAPI)
	}
	alerts := func(site, key string) string {
		t.Helper()
		var e config.Endpoint
		row := d.Ent.Endpoint.Query().Where(endpoint.Site(site), endpoint.Key(key)).OnlyX(ctx)
		if err := json.Unmarshal(row.Spec, &e); err != nil {
			t.Fatal(err)
		}
		if e.URL != "https://"+key+".test" {
			t.Errorf("%s/%s has the URL %q", site, key, e.URL)
		}
		var out []string
		for _, a := range e.Alerts {
			out = append(out, fmt.Sprint(a.Target, " ", a.FailureThreshold))
		}
		return strings.Join(out, ", ")
	}
	for _, site := range []string{"", "shop"} {
		d.Ent.AlertTarget.Create().SetSite(site).SetKey("ops").SetSource(alerttarget.SourceAPI).SetSpec([]byte("{}")).ExecX(ctx)
	}
	add("shop", "web", "other", "shop/ops", "ops").ExecX(ctx)
	add("shop", "off", "shop/ops").SetEnabled(false).ExecX(ctx)
	add("shop", "plain", "other").ExecX(ctx)

	template := d.Ent.CheckTemplate.Create().SetKey("http").SetName("http").SetSpec([]byte(`{"alerts": [{"target": "shop/ops"}]}`)).SaveX(ctx)
	if err := remove("shop"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "is used by check template http.") {
		t.Errorf("delete a target that a check template uses: %v", err)
	}
	if got := alerts("shop", "web"); got != "other 3, shop/ops 3, ops 3" {
		t.Errorf("the refused deletion left web's alerts as %q", got)
	}
	d.Ent.CheckTemplate.DeleteOne(template).ExecX(ctx)

	if err := remove("shop"); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"web": "other 3, ops 3", "off": "", "plain": "other 3"} {
		if got := alerts("shop", key); got != want {
			t.Errorf("%s has alerts %q, want %q", key, got, want)
		}
	}
	if n := d.Ent.AlertTarget.Query().CountX(ctx); n != 1 {
		t.Errorf("%d targets are left, want the global one", n)
	}
	var recorded []string
	for _, e := range d.Ent.AuditEntry.Query().Order(ent.Asc("key")).AllX(ctx) {
		recorded = append(recorded, fmt.Sprintf("%s %s %s/%s", e.ActorName, e.Action, e.Site, e.Key))
	}
	if got := strings.Join(recorded, ", "); got != "Ed update shop/off, Ed update shop/web" {
		t.Errorf("audit log has %q, want both changed endpoints", got)
	}

	add("", "file", "ops").SetSource(endpoint.SourceConfig).ExecX(ctx)
	if err := remove(""); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "is used by endpoint file.") {
		t.Errorf("delete a target that a config file's endpoint uses: %v", err)
	}
	if got := alerts("shop", "web"); got != "other 3, ops 3" {
		t.Errorf("the refused deletion left web's alerts as %q", got)
	}
	d.Ent.Endpoint.Delete().Where(endpoint.Key("file")).ExecX(ctx)

	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved, _ := json.Marshal(config.Endpoint{Site: "shop", Key: "web", URL: "https://web.test", Alerts: []config.Alert{{Target: "new", FailureThreshold: 5}}})
	tx.Endpoint.Update().Where(endpoint.Key("web")).SetSpec(saved).ExecX(ctx)
	if err := whileOpen(t, tx, func() error { return remove("") }); err != nil {
		t.Fatal(err)
	}
	if got := alerts("shop", "web"); got != "new 5" {
		t.Errorf("web saved during the deletion has alerts %q, want the saved ones", got)
	}

	_, err = s.DeleteAlertTarget(ctx, connect.NewRequest(&adminv1.DeleteAlertTargetRequest{Key: "ops", RemoveFromEndpoints: true, Propose: true}))
	if code(err) != connect.CodeInvalidArgument {
		t.Errorf("propose to remove a target from endpoints: %v, want invalid argument", err)
	}
}

// TestTargetDeletedDuringSave has an alert target deleted while something that
// names it is saved, in either order.
func TestTargetDeletedDuringSave(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	s := &admin.Service{DB: d, Regions: regions.New(d, nil)}
	conditions, alerts := []string{"[STATUS] == 200"}, []*adminv1.Alert{{Target: "ops"}}
	for name, save := range map[string]func() error{
		"endpoint": func() error {
			_, err := s.PutEndpoint(ctx, connect.NewRequest(&adminv1.PutEndpointRequest{Endpoint: &adminv1.Endpoint{
				Key: "web", Url: "https://web.test", Conditions: conditions, Alerts: alerts,
			}}))
			return err
		},
		"template": func() error {
			_, err := s.PutCheckTemplate(ctx, connect.NewRequest(&adminv1.PutCheckTemplateRequest{Template: &adminv1.CheckTemplate{
				Key: "web", Endpoint: &adminv1.Endpoint{Type: "http", Conditions: conditions, Alerts: alerts},
			}}))
			return err
		},
		"region": func() error {
			_, err := admin.RegionService{Service: s}.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: "eu", AlertTargets: []string{"ops"}}))
			return err
		},
	} {
		d.Ent.AlertTarget.Create().SetKey("ops").SetSource(alerttarget.SourceAPI).SetSpec([]byte("{}")).ExecX(ctx)
		tx, err := d.Ent.Tx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tx.AlertTarget.Delete().ExecX(ctx)
		if err := whileOpen(t, tx, save); code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), `unknown alert target "ops"`) {
			t.Errorf("saving the %s while its target is deleted: %v, want invalid argument", name, err)
		}
	}
	if d.Ent.Endpoint.Query().ExistX(ctx) || d.Ent.Region.Query().ExistX(ctx) {
		t.Error("an item is stored with a deleted target")
	}

	d.Ent.AlertTarget.Create().SetKey("ops").SetSource(alerttarget.SourceAPI).SetSpec([]byte("{}")).ExecX(ctx)
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "SELECT 1 FROM alert_targets FOR SHARE"); err != nil {
		t.Fatal(err)
	}
	tx.Region.Create().SetKey("eu").SetAlertTargets([]string{"ops"}).ExecX(ctx)
	err = whileOpen(t, tx, func() error {
		_, err := s.DeleteAlertTarget(ctx, connect.NewRequest(&adminv1.DeleteAlertTargetRequest{Key: "ops"}))
		return err
	})
	if code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "region eu") {
		t.Errorf("deleting the target while a region with it is saved: %v, want failed precondition", err)
	}
}

// TestRepoInUse has a repository's file and items of the admin API use each
// other.
func TestRepoInUse(t *testing.T) {
	ctx := context.Background()
	d := testdb.New(t)
	gh := gitopstest.New(t, "acme/ops", map[string]string{"argus.yaml": `
alertTargets: [{ key: ops, type: webhook, url: https://hooks.test }]
endpoints: [{ key: api, url: https://api.test, conditions: ["[STATUS] == 200"], regions: [eu], enabled: false }]
sites: [{ key: shop, hosts: [shop.test], endpoints: [{ key: web, url: https://web.test, conditions: ["[STATUS] == 200"], regions: [home, eu] }] }]
`})
	cfg, err := config.Parse([]byte("gitops: { repo: acme/ops, path: argus.yaml, apiUrl: " + gh.URL + ", token: t }\n"))
	if err != nil {
		t.Fatal(err)
	}
	store := regions.New(d, nil)
	s := &admin.Service{DB: d, Regions: store, GitOps: gitops.New(d, cfg, nil)}
	removeRegion := func() error {
		_, err := admin.RegionService{Service: s}.DeleteRegion(ctx, connect.NewRequest(&adminv1.DeleteRegionRequest{Key: "eu"}))
		return err
	}
	pull := func() string {
		t.Helper()
		if _, err := s.GitOps.Deployment().Pull(ctx); err != nil {
			t.Fatal(err)
		}
		reason, err := s.GitOps.Deployment().Error(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return reason
	}

	d.Ent.Region.Create().SetKey("eu").ExecX(ctx)
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := regions.Delete(ctx, tx, "eu"); err != nil {
		t.Fatal(err)
	}
	var reason string
	_ = whileOpen(t, tx, func() error { reason = pull(); return nil })
	if !strings.Contains(reason, `unknown region "eu"`) {
		t.Errorf("a file pulled while its region is deleted: %q, want it refused", reason)
	}
	if err := removeRegion(); err != nil {
		t.Errorf("delete a region that only a refused file names: %v", err)
	}

	d.Ent.Region.Create().SetKey("eu").ExecX(ctx)
	if reason := pull(); reason != "" {
		t.Fatal(reason)
	}
	if d.Ent.Endpoint.Query().ExistX(ctx) {
		t.Fatal("the file is synced already")
	}
	const used = "eu is used by endpoint api, endpoint shop/web."
	if err := removeRegion(); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), used) {
		t.Errorf("delete a region that a pulled file names: %v, want %q", err, used)
	}
	if err := jobs.SyncConfig(ctx, d, cfg, 0, "test"); err != nil {
		t.Fatal(err)
	}
	if n := d.Ent.Endpoint.Query().Where(endpoint.Enabled(true)).CountX(ctx); n != 1 {
		t.Errorf("%d endpoints are enabled after the sync, want 1", n)
	}
	if err := removeRegion(); code(err) != connect.CodeFailedPrecondition || strings.Count(err.Error(), "shop/web") != 1 {
		t.Errorf("delete a region that a synced file names: %v, want each endpoint once", err)
	}

	proposeRemoval := func() error {
		_, err := s.DeleteAlertTarget(ctx, connect.NewRequest(&adminv1.DeleteAlertTargetRequest{Key: "ops", Propose: true}))
		return err
	}
	d.Ent.Region.Update().SetAlertTargets([]string{"ops"}).ExecX(ctx)
	if err := proposeRemoval(); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "region eu") || len(gh.Open()) != 0 {
		t.Errorf("propose to delete a target that a region uses: %v, open %v", err, gh.Open())
	}
	d.Ent.Region.Update().ClearAlertTargets().ExecX(ctx)
	if err := proposeRemoval(); err != nil || len(gh.Open()) != 1 {
		t.Errorf("propose to delete an unused target: %v, open %v", err, gh.Open())
	}
}
