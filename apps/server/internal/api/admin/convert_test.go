package admin

import (
	"reflect"
	"testing"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
)

func TestEndpointClientOptionsRoundTrip(t *testing.T) {
	in := config.Endpoint{
		Key: "g", Type: "grpc", URL: "grpcs://api:443/my.Svc", Conditions: []string{"[BODY].status == SERVING"},
		Client: &config.ClientOptions{
			DNSResolver: "tcp://1.1.1.1:53",
			TLS:         &config.ClientTLS{CertFile: "/c.pem", KeyFile: "/k.pem", CAFile: "/ca.pem"},
		},
	}
	in.ApplyDefaults()
	out := endpointFromProto(endpointToProto(in))
	if !reflect.DeepEqual(out.Client, in.Client) {
		t.Errorf("client = %+v, want %+v", out.Client, in.Client)
	}
	if out.Client.TLS == nil || *out.Client.TLS != *in.Client.TLS {
		t.Errorf("tls = %+v", out.Client.TLS)
	}
}

func TestEndpointClientSSHRoundTrip(t *testing.T) {
	in := config.Endpoint{
		Key: "s", Type: "ssh", URL: "ssh://bastion", Conditions: []string{"[CONNECTED] == true"},
		Client: &config.ClientOptions{SSH: &config.ClientSSH{HostKeys: []string{"ssh-ed25519 AAAA", "ssh-rsa BBBB"}}},
	}
	in.ApplyDefaults()
	out := endpointFromProto(endpointToProto(in))
	if !reflect.DeepEqual(out.Client, in.Client) {
		t.Errorf("client = %+v, want %+v", out.Client, in.Client)
	}
}

func TestEndpointRegionsRoundTrip(t *testing.T) {
	in := config.Endpoint{Key: "r", URL: "https://r", Regions: []string{"home", "us", "eu"}, Quorum: 3}
	out := endpointFromProto(endpointToProto(in))
	if !reflect.DeepEqual(out.Regions, in.Regions) || out.Quorum != in.Quorum {
		t.Errorf("regions = %v quorum %d, want %v quorum %d", out.Regions, out.Quorum, in.Regions, in.Quorum)
	}
}

func TestEndpointAlertsRoundTrip(t *testing.T) {
	off := false
	in := config.Endpoint{Key: "a", URL: "https://a", Alerts: []config.Alert{
		{Target: "ops", FailureThreshold: 3, SuccessThreshold: 2},
		{Target: "ops", FailureThreshold: 1, SuccessThreshold: 1, SendOnResolved: &off, SendOnDegraded: &off, SendOnDisrupted: true},
	}}
	out := endpointFromProto(endpointToProto(in))
	if !reflect.DeepEqual(out.Alerts, in.Alerts) {
		t.Errorf("alerts = %+v, want %+v", out.Alerts, in.Alerts)
	}
}
