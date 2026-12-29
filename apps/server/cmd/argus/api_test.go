package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/ArnoldVanN/argus/apps/server/internal/api/auth"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/subscribers"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/session"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/sites"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/users"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1/adminv1connect"
)

func TestRegionTokenNeedsAdmin(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	const secret = "fedcba9876543210fedcba9876543210"
	cfg := &config.Config{Server: config.Server{InternalJWTSecret: secret, AdminAPIKeys: []string{adminKey}, SessionTTL: config.Duration(time.Hour)}}
	h, err := privateHandler(d, cfg, nil, sites.New(d, cfg.UI), regions.New(d, nil), nil, (*subscribers.Sender)(nil))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	client := func(token string) adminv1connect.RegionServiceClient {
		return adminv1connect.NewRegionServiceClient(http.DefaultClient, srv.URL, connect.WithInterceptors(withToken(token)))
	}
	signIn := func(role users.Role) string {
		t.Helper()
		user := session.User{Subject: "oidc:" + string(role)}
		people := users.New(d)
		if err := people.SignIn(ctx, user); err != nil {
			t.Fatal(err)
		}
		if _, err := people.SetRole(ctx, user.Subject, role); err != nil {
			t.Fatal(err)
		}
		id, _, err := session.New(d).Create(ctx, user, "", "")
		if err != nil {
			t.Fatal(err)
		}
		token, err := auth.Mint(secret, id, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}

	for _, tc := range []struct {
		name, token       string
		canPut, canCreate connect.Code
	}{
		{"viewer", signIn(users.None), connect.CodePermissionDenied, connect.CodePermissionDenied},
		{"editor", signIn(users.Editor), 0, connect.CodePermissionDenied},
		{"admin", signIn(users.Admin), 0, 0},
		{"API key", adminKey, 0, 0},
	} {
		c := client(tc.token)
		_, err := c.PutRegion(ctx, connect.NewRequest(&adminv1.PutRegionRequest{Key: "eu"}))
		if codeOf(err) != tc.canPut {
			t.Errorf("%s creates a region: %v, want code %v", tc.name, err, tc.canPut)
		}
		_, err = c.CreateRegionToken(ctx, connect.NewRequest(&adminv1.CreateRegionTokenRequest{Region: "eu", Name: "agents"}))
		if codeOf(err) != tc.canCreate {
			t.Errorf("%s creates a token: %v, want code %v", tc.name, err, tc.canCreate)
		}
	}
	if n := d.Ent.AuditEntry.Query().CountX(ctx); n != 3 {
		t.Errorf("%d audit entries, want the region and two tokens", n)
	}
}

func codeOf(err error) connect.Code {
	if err == nil {
		return 0
	}
	return connect.CodeOf(err)
}
