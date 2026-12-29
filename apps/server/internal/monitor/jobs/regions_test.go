package jobs

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

func TestWarnRegions(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	for key, in := range map[string][]string{"at-home": {"home"}, "in-eu": {"eu"}, "in-asia": {"asia"}, "in-us": {"home", "us"}, "off": {"us"}} {
		d.Ent.Endpoint.Create().SetSite("shop").SetKey(key).SetName(key).SetType("http").SetIntervalSeconds(60).
			SetSpec([]byte("{}")).SetRegions(in).SetEnabled(key != "off").ExecX(ctx)
	}
	d.Ent.Region.Create().SetKey("asia").ExecX(ctx)
	declared := []config.Region{{Key: "eu", Token: "0123456789abcdef0123456789abcdef"}, {Key: "issued"}, {Key: "tokenless"}}
	if _, _, err := regions.New(d, declared).Issue(ctx, "issued", "agents"); err != nil {
		t.Fatal(err)
	}

	got := logged(t, func() error { return WarnRegions(ctx, d, declared) })
	if len(got) != 2 || !strings.Contains(got[0], "shop/in-us") || !strings.Contains(got[0], `unknown region \"us\"`) || !strings.Contains(got[1], "tokenless") {
		t.Errorf("logged:\n%s\nwant one warning for shop/in-us and one for tokenless", strings.Join(got, "\n"))
	}
}

func TestWarnAlertTargets(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	d.Ent.AlertTarget.Create().SetKey("ops").SetSpec([]byte("{}")).ExecX(ctx)
	d.Ent.AlertTarget.Create().SetKey("oncall").SetSite("shop").SetSpec([]byte("{}")).ExecX(ctx)
	for key, alerts := range map[string]string{
		"fine":     `[{"target":"ops"},{"target":"shop/oncall"}]`,
		"broken":   `[{"target":"ops"},{"target":"removed"}]`,
		"disabled": `[{"target":"removed"}]`,
	} {
		d.Ent.Endpoint.Create().SetSite("shop").SetKey(key).SetName(key).SetType("http").SetIntervalSeconds(60).
			SetSpec([]byte(`{"alerts":` + alerts + `}`)).SetEnabled(key != "disabled").ExecX(ctx)
	}
	// A region can't use shop's target, so its bare key names nothing.
	d.Ent.Region.Create().SetKey("asia").SetAlertTargets([]string{"ops", "oncall"}).ExecX(ctx)

	got := logged(t, func() error { return WarnAlertTargets(ctx, d, nil) })
	if len(got) != 2 || !strings.Contains(got[0], `"endpoint":"shop/broken","alertTarget":"removed"`) || !strings.Contains(got[1], `"region":"asia","alertTarget":"oncall"`) {
		t.Errorf("logged:\n%s\nwant one warning for shop/broken and one for asia", strings.Join(got, "\n"))
	}
}

func logged(t *testing.T, run func() error) []string {
	t.Helper()
	var out bytes.Buffer
	logger := log.Logger
	log.Logger = zerolog.New(&out)
	defer func() { log.Logger = logger }()
	if err := run(); err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(out.String()), "\n")
}
