package regions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

func TestTokens(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	const configToken = "0123456789abcdef0123456789abcdef"
	declared := []config.Region{{Key: "eu", Token: configToken}, {Key: "us"}}
	s := New(d, declared)
	d.Ent.Region.Create().SetKey("asia").ExecX(ctx)
	if keys, err := s.Keys(ctx); err != nil || strings.Join(keys, " ") != "asia eu us" {
		t.Errorf("keys = %v, %v", keys, err)
	}

	want := func(token, region string) {
		t.Helper()
		got, err := s.Authenticate(ctx, token)
		if got != region || (region == "") != errors.Is(err, ErrInvalidToken) {
			t.Errorf("%.20s… is for %q, %v, want %q", token, got, err, region)
		}
	}
	want(configToken, "eu")
	for _, token := range []string{"", configToken + "x", marker, marker + "abc"} {
		want(token, "")
	}
	if _, _, err := s.Issue(ctx, "nope", "a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("token for a region that doesn't exist: %v", err)
	}

	issue := func(region string) (string, int) {
		t.Helper()
		token, row, err := s.Issue(ctx, region, "agents")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(token, row.Prefix+".") || len(token) != prefixLen+1+43 || strings.Contains(row.Hash, token[prefixLen+1:]) {
			t.Errorf("token %s is stored as %+v", token, row)
		}
		return token, row.ID
	}
	eu, euID := issue("eu")
	us, _ := issue("us")
	asia1, asia1ID := issue("asia")
	asia2, _ := issue("asia")
	want(configToken, "eu")
	want(eu, "eu")
	want(us, "us")
	want(asia1, "asia")
	want(asia2, "asia")
	want(eu[:len(eu)-1], "")

	used := func() time.Time { return *d.Ent.RegionToken.GetX(ctx, euID).LastUsedAt }
	first := used()
	want(eu, "eu")
	if !used().Equal(first) {
		t.Error("last_used_at was written again within a minute")
	}
	d.Ent.RegionToken.UpdateOneID(euID).SetLastUsedAt(first.Add(-touchEvery)).ExecX(ctx)
	want(eu, "eu")
	if used().Before(first) {
		t.Error("last_used_at wasn't written after a minute")
	}

	d.Ent.RegionToken.DeleteOneID(asia1ID).ExecX(ctx)
	want(asia1, "")
	want(asia2, "asia")
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(Delete(ctx, tx, "asia"), tx.Commit()); err != nil {
		t.Fatal(err)
	}
	want(asia2, "")
	want(us, "us")

	s = New(d, declared[:1])
	want(us, "")
	want(eu, "eu")

	d.Close()
	if _, err := s.Authenticate(ctx, eu); err == nil || errors.Is(err, ErrInvalidToken) {
		t.Errorf("without a database: %v, want an error other than ErrInvalidToken", err)
	}
}
