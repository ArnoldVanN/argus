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
		{"unknown", http, func(e *Endpoint) { e.Regions = []string{"home", "hmoe"} }, `unknown region "hmoe"`},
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
