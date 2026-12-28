package checker

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
)

func TestHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/down" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"status":"UP"}`))
	}))
	defer srv.Close()

	ok := runOpen(&config.Endpoint{
		Type: "http", Method: "GET", URL: srv.URL, Timeout: config.Duration(time.Second),
		Conditions: []string{"[STATUS] == 200", "[BODY].status == UP", "[RESPONSE_TIME] < 1000"},
	})
	if !ok.Success {
		t.Fatalf("expected success, got %+v", ok)
	}

	down := runOpen(&config.Endpoint{
		Type: "http", Method: "GET", URL: srv.URL + "/down", Timeout: config.Duration(time.Second),
		Conditions: []string{"[STATUS] == 200"},
	})
	if down.Success || down.Conditions[0].Success {
		t.Fatalf("expected failure, got %+v", down)
	}
}

func TestDegraded(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stalls" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}))
	defer srv.Close()
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	toPlain := httptest.NewTLSServer(http.RedirectHandler(plain.URL, http.StatusFound))
	defer toPlain.Close()
	const slow, expiring = "[RESPONSE_TIME] < 1", "[CERTIFICATE_EXPIRATION] > 200y"
	for _, tc := range []struct {
		name       string
		url        string
		conditions []string
		success    bool
		degraded   bool
	}{
		{"all hold", srv.URL, []string{"[STATUS] == 200", "[RESPONSE_TIME] < 10s"}, true, false},
		{"slow", srv.URL, []string{"[STATUS] == 200", slow}, true, true},
		{"expiring certificate", srv.URL, []string{expiring}, true, true},
		{"redirected to plain HTTP", toPlain.URL, []string{expiring}, false, false},
		{"slow with the wrong status", srv.URL, []string{slow, "[STATUS] == 500"}, false, false},
		{"malformed", srv.URL, []string{"[RESPONSE_TIME] < fast"}, false, false},
		{"unreachable", "https://127.0.0.1:1", []string{expiring}, false, false},
		{"times out after connecting", srv.URL + "/stalls", []string{"[STATUS] == 200", slow}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := runOpen(&config.Endpoint{
				Type: "http", Method: "GET", URL: tc.url, Insecure: true,
				Timeout: config.Duration(500 * time.Millisecond), Conditions: tc.conditions,
			})
			if out.Success != tc.success || out.Degraded != tc.degraded {
				t.Errorf("success %v and degraded %v, want %v and %v: %+v", out.Success, out.Degraded, tc.success, tc.degraded, out)
			}
			if !tc.success || tc.degraded {
				if len(out.Failed) == 0 {
					t.Error("no failed conditions for the alert")
				}
			}
		})
	}
}

func TestTCP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	addr := l.Addr().String()

	up := runOpen(&config.Endpoint{
		Type: "tcp", URL: "tcp://" + addr, Timeout: config.Duration(time.Second),
		Conditions: []string{"[CONNECTED] == true"},
	})
	if !up.Success {
		t.Fatalf("expected success, got %+v", up)
	}
	l.Close()

	down := runOpen(&config.Endpoint{
		Type: "tcp", URL: "tcp://" + addr, Timeout: config.Duration(time.Second),
		Conditions: []string{"[CONNECTED] == true"},
	})
	if down.Success {
		t.Fatalf("expected failure after close, got %+v", down)
	}
}
