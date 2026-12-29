package secrets_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

func TestStore(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	sec, err := secrets.New(d, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "", "TOKEN", "deployment-value"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "acme", "TOKEN", "site-value"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "", "bad-name", "x"); err == nil {
		t.Error("an invalid name should be refused")
	}

	for site, want := range map[string]string{"": "a deployment-value b", "acme": "a site-value b"} {
		if got, err := sec.Resolve(ctx, site, "a ${secret:TOKEN} b"); err != nil || got != want {
			t.Errorf("resolve in %q = %q, %v, want %q", site, got, err, want)
		}
	}
	if _, err := sec.Resolve(ctx, "other", "${secret:TOKEN}"); err == nil || !strings.Contains(err.Error(), "isn't in site other's secrets") {
		t.Errorf("another site's secret: %v", err)
	}
	if got, err := (*secrets.Store)(nil).Resolve(ctx, "", "no references"); err != nil || got != "no references" {
		t.Errorf("nil store without references = %q, %v", got, err)
	}
	if _, err := (*secrets.Store)(nil).Resolve(ctx, "", "${secret:TOKEN}"); err == nil {
		t.Error("a nil store should fail on a reference")
	}

	// The value is stored encrypted, and doesn't decrypt with another key.
	row := d.Ent.Secret.Query().FirstX(ctx)
	if strings.Contains(string(row.Value), "value") {
		t.Error("value stored in plain text")
	}
	other, err := secrets.New(d, strings.Repeat("o", 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Resolve(ctx, "", "${secret:TOKEN}"); err == nil || !strings.Contains(err.Error(), "can't be decrypted") {
		t.Errorf("another key: %v", err)
	}

	e := config.Endpoint{URL: "https://x.test/?k=${secret:TOKEN}", Headers: map[string]string{"Authorization": "Bearer ${secret:TOKEN}"},
		Conditions: []string{"[STATUS] == 200", "[BODY].token == ${secret:TOKEN}"}}
	stored := e.Headers
	fill, redact, err := sec.ResolveEndpoint(ctx, "", &e)
	if err != nil || e.URL != "https://x.test/?k=deployment-value" || e.Headers["Authorization"] != "Bearer deployment-value" {
		t.Fatalf("resolved endpoint = %+v, %v", e, err)
	}
	if c := e.Conditions[1]; c != "[BODY].token == ${secret:TOKEN}" || fill(c) != "[BODY].token == deployment-value" {
		t.Errorf("condition = %q, filled in %q", c, fill(c))
	}
	if stored["Authorization"] != "Bearer ${secret:TOKEN}" {
		t.Error("resolving changed the stored headers")
	}
	if got := redact(`Get "https://x.test/?k=deployment-value": timeout`); got != `Get "https://x.test/?k=${secret:TOKEN}": timeout` {
		t.Errorf("redacted = %q", got)
	}

	loaded, err := sec.Load(ctx, []string{"", "acme"})
	if err != nil {
		t.Fatal(err)
	}
	for site, want := range map[string]string{"": "deployment-value", "acme": "site-value"} {
		values, err := loaded.EndpointValues(site, &config.Endpoint{URL: "https://x.test", Conditions: []string{"[BODY] == ${secret:TOKEN}"}})
		if err != nil || len(values) != 1 || values["TOKEN"] != want {
			t.Errorf("loaded values in %q = %v, %v, want %q", site, values, err, want)
		}
	}
	if _, err := loaded.EndpointValues("acme", &config.Endpoint{Body: "${secret:NOPE}"}); err == nil || !strings.Contains(err.Error(), "isn't in site acme's secrets") {
		t.Errorf("loaded missing secret: %v", err)
	}
	revisions := map[string]string{}
	previousKey, err := secrets.New(d, strings.Repeat("k", 32), strings.Repeat("p", 32))
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]*secrets.Store{"key": sec, "other key": other, "previous key": previousKey, "no key": nil} {
		rev, err := s.Revision(ctx, []string{"", "acme"})
		if again, _ := s.Revision(ctx, []string{"", "acme"}); err != nil || again != rev {
			t.Errorf("%s: revision %q then %q, %v", name, rev, again, err)
		}
		if same, ok := revisions[rev]; ok {
			t.Errorf("the revisions with %s and %s are equal", name, same)
		}
		revisions[rev] = name
	}
	if loaded, err = (*secrets.Store)(nil).Load(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if values, err := loaded.EndpointValues("", &config.Endpoint{URL: "https://x.test"}); err != nil || len(values) != 0 {
		t.Errorf("nil store without references = %v, %v", values, err)
	}
	if _, err := loaded.EndpointValues("", &config.Endpoint{Body: "${secret:TOKEN}"}); err == nil {
		t.Error("a nil store should fail on a reference")
	}

	if err := sec.Set(ctx, "odd", "TOKEN", "p&ss\"wo\\rd\"\n"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "odd", "PREFIX", "p&ss\"wo\n\n\n\n\n\n"); err != nil {
		t.Fatal(err)
	}
	e = config.Endpoint{Body: "${secret:PREFIX}", Conditions: []string{"[BODY] == ${secret:TOKEN}"}}
	fill, redact, err = sec.ResolveEndpoint(ctx, "odd", &e)
	if err != nil {
		t.Fatal(err)
	}
	if e.Body != "p&ss\"wo\n\n\n\n\n\n" {
		t.Errorf("body = %q, want the value as stored", e.Body)
	}
	if got, want := fill(e.Conditions[0]), `[BODY] == p&ss"wo\rd"`; got != want {
		t.Errorf("condition filled in %q, want %q", got, want)
	}
	for _, text := range []string{`p&ss"wo\rd"`, `p&ss\"wo\\rd\"`} {
		if got := redact("[" + text + "]"); got != "[${secret:TOKEN}]" {
			t.Errorf("redacted %s = %q", text, got)
		}
	}
	if err := sec.Set(ctx, "odd", "TOKEN", "ab/cd+é&<gh"); err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "odd", "PREFIX", "ab/cd+"); err != nil {
		t.Fatal(err)
	}
	_, redact, err = sec.ResolveEndpoint(ctx, "odd", &config.Endpoint{Body: "${secret:TOKEN} ${secret:PREFIX}"})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{`ab/cd+é&<gh`, `ab\/cd+\u00e9&<gh`, `ab/cd+é\u0026\u003cgh`, `ab/cd\u002B\u00E9\u0026\u003Cgh`} {
		if got := redact(`{"k":"` + text + `"}`); got != `{"k":"${secret:TOKEN}"}` {
			t.Errorf("redacted %s = %q", text, got)
		}
	}
	if got := redact(`{"k":"a\/b"}`); got != `{"k":"a\/b"}` {
		t.Errorf("text without a secret = %q, want it unchanged", got)
	}
	for _, name := range []string{"TOKEN", "PREFIX"} {
		if _, err := sec.Delete(ctx, "odd", name); err != nil {
			t.Fatal(err)
		}
	}

	if err := sec.Missing(ctx, "", "${secret:TOKEN} ${secret:NOPE}"); err == nil || !strings.Contains(err.Error(), "${secret:NOPE}") || strings.Contains(err.Error(), "${secret:TOKEN}") {
		t.Errorf("missing = %v", err)
	}
	if ok, err := sec.Delete(ctx, "acme", "TOKEN"); !ok || err != nil {
		t.Errorf("delete = %v, %v", ok, err)
	}
	if list, err := sec.List(ctx); err != nil || len(list) != 1 || list[0].Name != "TOKEN" || list[0].Site != "" {
		t.Errorf("list = %v, %v", list, err)
	}
}

func TestRotate(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	oldKey, newKey := strings.Repeat("o", 32), strings.Repeat("n", 32)
	old, err := secrets.New(d, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range []string{"", "acme"} {
		if err := old.Set(ctx, site, "TOKEN", "value-"+site); err != nil {
			t.Fatal(err)
		}
	}

	rotating, err := secrets.New(d, newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rotating.Resolve(ctx, "acme", "${secret:TOKEN}"); err != nil || got != "value-acme" {
		t.Errorf("before rotating = %q, %v", got, err)
	}
	if err := rotating.Set(ctx, "", "FRESH", "fresh"); err != nil {
		t.Fatal(err)
	}
	if n, err := rotating.Rotate(ctx); err != nil || n != 2 {
		t.Errorf("rotate = %d, %v, want 2", n, err)
	}
	if n, err := rotating.Rotate(ctx); err != nil || n != 0 {
		t.Errorf("second rotate = %d, %v, want 0", n, err)
	}

	rotated, err := secrets.New(d, newKey)
	if err != nil {
		t.Fatal(err)
	}
	for site, want := range map[string]string{"": "value- fresh", "acme": "value-acme"} {
		text := "${secret:TOKEN}"
		if site == "" {
			text += " ${secret:FRESH}"
		}
		if got, err := rotated.Resolve(ctx, site, text); err != nil || got != want {
			t.Errorf("after rotating, %q = %q, %v, want %q", site, got, err, want)
		}
	}
	if _, err := old.Resolve(ctx, "", "${secret:TOKEN}"); err == nil {
		t.Error("the previous key still decrypts a rotated secret")
	}

	wrong, err := secrets.New(d, strings.Repeat("w", 32), oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := wrong.Rotate(ctx); n != 0 || err != nil {
		t.Errorf("rotate with neither key = %d, %v", n, err)
	}
	if st, err := wrong.Status(ctx); err != nil || st.Unreadable != 3 || st.Pending != 0 {
		t.Errorf("status with neither key = %+v, %v", st, err)
	}
	if _, err := wrong.Resolve(ctx, "", "${secret:TOKEN}"); err == nil || !strings.Contains(err.Error(), "ARGUS_SECRETS_KEY_PREVIOUS") {
		t.Errorf("resolve with neither key: %v", err)
	}
}

// A worker re-encrypts only once every live replica has the new key.
func TestReplicaRotates(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	oldKey, newKey := strings.Repeat("o", 32), strings.Repeat("n", 32)
	old, err := secrets.New(d, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Set(ctx, "", "TOKEN", "value"); err != nil {
		t.Fatal(err)
	}
	// A replica of the previous rollout, still on the old key.
	d.Ent.Replica.Create().SetID("old").SetHostname("old").SetKeyID(old.KeyID()).SetLastHeartbeat(time.Now()).ExecX(ctx)

	sec, err := secrets.New(d, newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		(&secrets.Replica{DB: d, Secrets: sec, Reencrypt: true, Interval: 20 * time.Millisecond}).Run(ctx)
		close(done)
	}()
	status := func() secrets.Status {
		st, err := sec.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	waitFor(t, func() bool { return status().Replicas == 2 })
	time.Sleep(100 * time.Millisecond)
	if st := status(); st.Pending != 1 || st.ReplicasOnKey != 1 {
		t.Fatalf("with a replica on the old key = %+v, want the secret left on it", st)
	}

	d.Ent.Replica.DeleteOneID("old").ExecX(ctx)
	waitFor(t, func() bool { return status().Pending == 0 })
	if _, err := old.Resolve(ctx, "", "${secret:TOKEN}"); err == nil {
		t.Error("the old key still decrypts the secret")
	}

	cancel()
	<-done
	if n := d.Ent.Replica.Query().CountX(context.Background()); n != 0 {
		t.Errorf("%d replica rows after shutdown, want 0", n)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 250 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out")
}
