package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

// TestSecretInCondition checks that a condition compares with the secret's
// value, and that the outcome only has the reference.
func TestSecretInCondition(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	sec, err := secrets.New(d, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := sec.Set(ctx, "", "TOKEN", "1234"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"token": "1234"}`))
	}))
	defer srv.Close()

	conditions := []string{"[BODY].token == ${secret:TOKEN}", "[BODY].token != ${secret:TOKEN}"}
	spec := &config.Endpoint{Key: "api", URL: srv.URL, Conditions: conditions}
	spec.ApplyDefaults()
	out := (&Worker{Secrets: sec}).run(ctx, spec, "", nil)

	if len(out.Conditions) != 2 || !out.Conditions[0].Success || out.Conditions[1].Success {
		t.Fatalf("conditions = %+v, want the first to hold and the second to fail", out.Conditions)
	}
	for i, c := range out.Conditions {
		if c.Condition != conditions[i] {
			t.Errorf("condition %d = %q, want %q", i, c.Condition, conditions[i])
		}
	}
	if want := "[BODY].token != ${secret:TOKEN}"; len(out.Failed) != 1 || out.Failed[0] != want {
		t.Errorf("failed conditions = %q, want %q", out.Failed, want)
	}
}
