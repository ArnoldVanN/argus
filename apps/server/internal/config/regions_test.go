package config

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateRegions(t *testing.T) {
	http := Endpoint{Key: "a", URL: "https://a", Conditions: []string{"[STATUS] == 200"}}
	push := Endpoint{Key: "a", Token: "0123456789abcdef"}
	for _, tc := range []struct {
		name string
		e    Endpoint
		set  func(*Endpoint)
		want string
	}{
		{"none", http, func(*Endpoint) {}, ""},
		{"home", http, func(e *Endpoint) { e.Regions, e.Quorum = []string{"home"}, 1 }, ""},
		{"duplicate", http, func(e *Endpoint) { e.Regions = []string{"eu", "eu"} }, "duplicate region"},
		{"quorum too high", http, func(e *Endpoint) { e.Regions, e.Quorum = []string{"eu", "us"}, 3 }, "quorum must be"},
		{"quorum without regions", http, func(e *Endpoint) { e.Quorum = 2 }, "quorum must be"},
		{"push at home", push, func(e *Endpoint) { e.Regions = []string{"home"} }, ""},
		{"push elsewhere", push, func(e *Endpoint) { e.Regions = []string{"us"} }, "push endpoints"},
		{"tls files elsewhere", http, func(e *Endpoint) {
			e.Regions, e.Client = []string{"us"}, &ClientOptions{TLS: &ClientTLS{CAFile: "/ca.pem"}}
		}, "client.tls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := tc.e
			tc.set(&e)
			e.ApplyDefaults()
			err := errors.Join(e.Validate("endpoints[0]")...)
			if tc.want == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

func TestConfigRegions(t *testing.T) {
	const (
		token    = "0123456789abcdef0123456789abcdef"
		endpoint = "\nendpoints: [{ key: a, url: 'https://a', conditions: ['[STATUS] == 200'], regions: [home, eu] }]"
	)
	for _, tc := range []struct{ name, yaml, want string }{
		{"known", "regions: [{ key: eu, token: " + token + " }]" + endpoint, ""},
		{"none", "ui: {}" + endpoint, `unknown region "eu", must be one of: home`},
		{"other", "regions: [{ key: us, token: " + token + " }]" + endpoint, `unknown region "eu", must be one of: home, us`},
		{"home", "regions: [{ key: home, token: " + token + " }]", "region of the argus workers"},
		{"duplicate key", "regions: [{ key: eu, token: " + token + " }, { key: eu, token: x" + token + " }]", "duplicate key"},
		{"invalid key", "regions: [{ key: EU, token: " + token + " }]", "key must match"},
		{"short token", "regions: [{ key: eu, token: short }]", "at least 32 characters"},
		{"no token", "regions: [{ key: eu }, { key: us }]" + endpoint, ""},
		{"shared token", "regions: [{ key: eu, token: " + token + " }, { key: us, token: " + token + " }]", "also another region's"},
		{"alert target", "regions: [{ key: eu, alertTargets: [ops] }]\nalertTargets: [{ key: ops, type: webhook, url: 'https://hook' }]", ""},
		{"unknown alert target", "regions: [{ key: eu, alertTargets: [ops] }]", `regions[0] (eu): unknown alert target "ops"`},
		{"a site's alert target", "regions: [{ key: eu, alertTargets: [ops] }]\nsites: [{ key: shop, hosts: [shop.test], alertTargets: [{ key: ops, type: webhook, url: 'https://hook' }] }]", `unknown alert target "ops". A region can only use targets without a site`},
		{"stored secret", "regions: [{ key: eu, token: '${secret:A_REGION_TOKEN_WITH_A_LONG_NAME}' }]", "can't reference a stored secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			if tc.want == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("error = %v, want one containing %q", err, tc.want)
			}
		})
	}
}
