package notify

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/ent/alerttarget"
	"github.com/ArnoldVanN/argus/apps/server/ent/notification"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/netguard"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/testdb"
)

var ev = Event{
	Kind: Triggered, Status: "down", Target: "x", EndpointKey: "api", EndpointName: "API", Site: "acme",
	Description: "Paging the API team", Error: "status 500", At: time.Date(2026, 10, 29, 8, 0, 0, 0, time.UTC),
	URL: "https://api.acme.test/health", FailedConditions: []string{"[STATUS] (500) == 200"}, Failures: 3,
}

// capture serves one request and returns its headers and decoded JSON body.
func capture(t *testing.T, status int) (string, func() (http.Header, map[string]any)) {
	var mu sync.Mutex
	var h http.Header
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		h = r.Header.Clone()
		h.Set("X-Method", r.Method)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() (http.Header, map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		return h, body
	}
}

func TestWebhook(t *testing.T) {
	url, got := capture(t, http.StatusOK)
	w := &webhook{method: "PUT", url: url, headers: map[string]string{"Authorization": "Bearer s3cret"}, client: http.DefaultClient}
	if err := w.Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	h, body := got()
	if h.Get("X-Method") != "PUT" || h.Get("Authorization") != "Bearer s3cret" || h.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", h)
	}
	if body["kind"] != "triggered" || body["status"] != "down" || body["endpointKey"] != "api" || body["error"] != "status 500" || body["at"] != "2026-10-29T08:00:00Z" {
		t.Errorf("body = %v", body)
	}
}

func TestSlackAndDiscord(t *testing.T) {
	url, got := capture(t, http.StatusOK)
	if err := (&slack{url: url, client: http.DefaultClient}).Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	_, body := got()
	att := body["attachments"].([]any)[0].(map[string]any)
	if body["text"] != "acme / API is down" || att["color"] != "#e5484d" || att["text"] != "Paging the API team\nError: status 500" ||
		att["title_link"] != "https://api.acme.test/health" {
		t.Errorf("slack body = %v", body)
	}
	if f := att["fields"].([]any)[0].(map[string]any); f["title"] != "Failed conditions" || f["value"] != "```[STATUS] (500) == 200```" {
		t.Errorf("slack fields = %v", att["fields"])
	}

	url, got = capture(t, http.StatusNoContent)
	resolved := ev
	resolved.Status, resolved.PreviousStatus = "up", "down"
	resolved.Kind, resolved.Error, resolved.FailedConditions, resolved.Failures, resolved.DowntimeMs = Resolved, "", nil, 0, (65 * time.Minute).Milliseconds()
	if err := (&discord{url: url, client: http.DefaultClient}).Notify(context.Background(), resolved); err != nil {
		t.Fatal(err)
	}
	_, body = got()
	emb := body["embeds"].([]any)[0].(map[string]any)
	if emb["title"] != "acme / API is back up" || emb["color"] != float64(colorUp) || emb["description"] != "Paging the API team" ||
		emb["url"] != "https://api.acme.test/health" {
		t.Errorf("discord body = %v", body)
	}
	if f := emb["fields"].([]any); len(f) != 1 || f[0].(map[string]any)["name"] != "Downtime" || f[0].(map[string]any)["value"] != "1h5m" {
		t.Errorf("discord fields = %v", f)
	}
}

func TestTitleAndColor(t *testing.T) {
	for _, tc := range []struct {
		ev    Event
		title string
		color int
	}{
		{Event{Kind: Triggered, Status: "down"}, "API is down", colorDown},
		{Event{Kind: Triggered, Status: "down", PreviousStatus: "degraded"}, "API is down", colorDown},
		{Event{Kind: Triggered, Status: "degraded"}, "API is degraded", colorPartial},
		{Event{Kind: Triggered, Status: "disrupted"}, "API is disrupted", colorPartial},
		{Event{Kind: Resolved, Status: "up", PreviousStatus: "down"}, "API is back up", colorUp},
		{Event{Kind: Resolved, Status: "up", PreviousStatus: "degraded"}, "API is no longer degraded", colorUp},
		{Event{Kind: Resolved, Status: "disrupted", PreviousStatus: "down"}, "API is no longer down, but still disrupted", colorPartial},
		// Resolved before the endpoint's own success threshold.
		{Event{Kind: Resolved, Status: "down", PreviousStatus: "down"}, "API is passing checks again", colorUp},
		{Event{Kind: Resolved, Status: "degraded", PreviousStatus: "degraded"}, "API is passing checks again", colorPartial},
		// Queued by a version that didn't store a status.
		{Event{Kind: Triggered}, "API is down", colorDown},
		{Event{Kind: Resolved}, "API is back up", colorUp},
	} {
		tc.ev.EndpointName = "API"
		if got := tc.ev.Title(); got != tc.title || color(tc.ev) != tc.color {
			t.Errorf("%s with status %q after %q: title %q and color %x, want %q and %x",
				tc.ev.Kind, tc.ev.Status, tc.ev.PreviousStatus, got, color(tc.ev), tc.title, tc.color)
		}
	}
}

func TestRegionMessage(t *testing.T) {
	lost := Event{Kind: Triggered, Region: "eu-west", Status: "down", Error: "no agent", At: ev.At}
	if got := lost.Title(); got != "Region eu-west is down" {
		t.Errorf("title %q", got)
	}
	if got := (Event{Kind: Resolved, Region: "eu-west", Status: "up", PreviousStatus: "down"}).Title(); got != "Region eu-west is back up" {
		t.Errorf("title once it's resolved %q", got)
	}
	if msg := string(message("argus@test", []string{"ops@test"}, lost)); strings.Contains(msg, "Endpoint:") || !strings.Contains(msg, "Error: no agent") {
		t.Errorf("email:\n%s", msg)
	}
	if b, _ := json.Marshal(lost); strings.Contains(string(b), "endpoint") || !strings.Contains(string(b), `"region":"eu-west"`) {
		t.Errorf("webhook body %s", b)
	}
}

// A region's events are sent in order for each target, and don't wait for
// another region's.
func TestDispatcherRegionOrder(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	enqueue := func(region, target string, kind Kind) {
		t.Helper()
		tx, err := d.Ent.Tx(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := EnqueueRegion(ctx, tx, region, []Event{{Kind: kind, Target: target, Region: region, At: ev.At}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var sent []string
	disp := New(d, nil)
	disp.Register("webhook", notifierFunc(func(e Event) error {
		sent = append(sent, e.Region+" "+string(e.Kind))
		if e.Region == "eu" {
			return errors.New("refused")
		}
		return nil
	}))
	spec, _ := json.Marshal(config.AlertTarget{Type: "webhook", URL: "https://hook.test"})
	d.Ent.AlertTarget.Create().SetKey("ops").SetSpec(spec).SetSource(alerttarget.SourceAPI).ExecX(ctx)
	enqueue("eu", "ops", Triggered)
	enqueue("eu", "ops", Resolved)
	enqueue("us", "ops", Triggered)
	enqueue("us", "ops", Resolved)
	d.Ent.Notification.Update().Where(notification.Region("eu")).SetNextAttemptAt(time.Now().Add(-time.Second)).ExecX(ctx)
	for range 4 {
		if _, err := disp.sendNext(ctx); err != nil {
			t.Fatal(err)
		}
		// The failed one is tried again in 10 seconds at the earliest.
		d.Ent.Notification.Update().Where(notification.AttemptsGT(0)).SetNextAttemptAt(time.Now().Add(time.Hour)).ExecX(ctx)
	}
	if got := strings.Join(sent, ", "); got != "eu triggered, us triggered, us resolved" {
		t.Errorf("sent %s", got)
	}
}

func TestHTTPError(t *testing.T) {
	url, _ := capture(t, http.StatusBadRequest)
	err := (&slack{url: url, client: http.DefaultClient}).Notify(context.Background(), ev)
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Errorf("err = %v, want the status", err)
	}
}

// smtpServer accepts one plaintext session and returns the recipients and the
// message data.
func smtpServer(t *testing.T) (string, int, <-chan []string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	out := make(chan []string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		say := func(s string) { conn.Write([]byte(s + "\r\n")) }
		say("220 test")
		var rcpts []string
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.Fields(line)[0])
			switch cmd {
			case "EHLO", "HELO":
				say("250 test")
			case "RCPT":
				rcpts = append(rcpts, strings.TrimSpace(line))
				say("250 ok")
			case "DATA":
				say("354 go")
				for {
					l, err := r.ReadString('\n')
					if err != nil || l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				say("250 queued")
			case "QUIT":
				say("221 bye")
				out <- append(rcpts, data.String())
				return
			default:
				say("250 ok")
			}
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port, out
}

func TestEmail(t *testing.T) {
	host, port, got := smtpServer(t)
	m := &email{smtp: config.SMTP{Host: host, Port: port, From: "Argus <argus@acme.test>"}, to: []string{"ops@acme.test", "Dev <dev@acme.test>"}}
	if err := m.Notify(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	res := <-got
	if res[0] != "RCPT TO:<ops@acme.test>" || res[1] != "RCPT TO:<dev@acme.test>" {
		t.Errorf("recipients = %v", res[:2])
	}
	msg := res[2]
	for _, want := range []string{"Subject: acme / API is down\r\n", "To: ops@acme.test, Dev <dev@acme.test>\r\n", "\r\nError: status 500\r\n",
		"Failed conditions:\r\n  [STATUS] (500) == 200\r\n", "Consecutive failures: 3\r\n", "URL: https://api.acme.test/health\r\n"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}

type flaky struct {
	mu    sync.Mutex
	fails int
	got   []Kind
}

func (f *flaky) Notify(_ context.Context, ev Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fails > 0 {
		f.fails--
		return errors.New("unavailable")
	}
	f.got = append(f.got, ev.Kind)
	return nil
}

func TestDispatcherStop(t *testing.T) {
	d := testdb.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	defer func(old time.Duration) { stopTimeout = old }(stopTimeout)
	var sent int
	disp := New(d, nil)
	disp.Register("test", notifierFunc(func(Event) error {
		sent++
		time.Sleep(50 * time.Millisecond)
		return nil
	}))
	d.Ent.AlertTarget.Create().SetKey("x").SetSpec([]byte(`{"type":"test"}`)).ExecX(context.Background())
	enqueue := func(n int) {
		t.Helper()
		tx, err := d.Ent.Tx(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			if err := EnqueueRegion(context.Background(), tx, "eu", []Event{{Kind: Triggered, Target: "x", Region: "eu"}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	enqueue(2)
	if disp.Run(ctx); sent != 2 {
		t.Errorf("sent %d of the 2 queued events when stopping", sent)
	}
	sent, stopTimeout = 0, 120*time.Millisecond
	enqueue(20)
	if disp.Run(ctx); sent == 0 || sent > 3 {
		t.Errorf("sent %d events when stopping, want only those that start within %s", sent, stopTimeout)
	}
}

func TestDispatcherRetriesInOrder(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	firstBackoff = time.Millisecond
	ep := d.Ent.Endpoint.Create().SetKey("api").SetName("API").SetType("http").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)
	d.Ent.AlertTarget.Create().SetKey("x").SetSpec([]byte(`{"type":"test"}`)).ExecX(ctx)

	resolved := ev
	resolved.Kind = Resolved
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(ctx, tx, ep.ID, []Event{ev, resolved}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	f := &flaky{fails: 2}
	disp := New(d, nil)
	disp.Register("test", f)

	// While another worker holds the trigger, the resolve must wait for it.
	other, err := d.SQL.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.ExecContext(ctx, `SELECT id FROM notifications ORDER BY id LIMIT 1 FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	if sent, err := disp.sendNext(ctx); err != nil || sent {
		t.Fatalf("sendNext with the trigger locked = %v, %v; want nothing to send", sent, err)
	}
	// That worker dies before sending.
	other.Rollback()

	for range 20 {
		if _, err := disp.sendNext(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(f.got) != 2 || f.got[0] != Triggered || f.got[1] != Resolved {
		t.Errorf("delivered %v, want [triggered resolved]", f.got)
	}
	if n := d.Ent.Notification.Query().CountX(ctx); n != 0 {
		t.Errorf("%d notifications left in the queue, want 0", n)
	}
}

type notifierFunc func(Event) error

func (f notifierFunc) Notify(_ context.Context, ev Event) error { return f(ev) }

// Postgres refuses some text a webhook can answer an error with. The failed
// attempt has to be stored anyway, or the alert is resent forever and blocks
// the ones queued after it.
func TestDispatcherStoresAnyError(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	backoff := firstBackoff
	firstBackoff = time.Hour
	t.Cleanup(func() { firstBackoff = backoff })
	ep := d.Ent.Endpoint.Create().SetKey("api").SetName("API").SetType("http").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)
	var evs []Event
	for _, target := range []string{"broken", "fine"} {
		d.Ent.AlertTarget.Create().SetKey(target).SetSpec([]byte(`{"type":"` + target + `"}`)).ExecX(ctx)
		e := ev
		e.Target = target
		evs = append(evs, e)
	}
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(ctx, tx, ep.ID, evs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	disp := New(d, nil)
	disp.Register("broken", notifierFunc(func(Event) error { return errors.New("500: \xff\x00") }))
	delivered := 0
	disp.Register("fine", notifierFunc(func(Event) error { delivered++; return nil }))
	for range 2 {
		if _, err := disp.sendNext(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if delivered != 1 {
		t.Errorf("the alert to the working target was delivered %d times, want 1", delivered)
	}
	if n := d.Ent.Notification.Query().OnlyX(ctx); n.Target != "broken" || n.Attempts != 1 || n.LastError != "500: \uFFFD\uFFFD" {
		t.Errorf("queued = %s with %d attempts and error %q, want broken with 1", n.Target, n.Attempts, n.LastError)
	}
}

func TestDispatcherSendsToAlertTargets(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	ep := d.Ent.Endpoint.Create().SetKey("fleet").SetName("Fleet").SetType("push").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)

	url, got := capture(t, http.StatusOK)
	spec, _ := json.Marshal(config.AlertTarget{Type: "webhook", URL: url, Headers: map[string]string{"X-Org": "42"}})
	d.Ent.AlertTarget.Create().SetKey("org-42").SetSpec(spec).ExecX(ctx)

	toTarget := Event{Kind: Triggered, Target: "org-42", EndpointKey: "fleet", EndpointName: "Fleet", At: ev.At}
	gone := toTarget
	gone.Target = "deleted"
	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(ctx, tx, ep.ID, []Event{toTarget, gone}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if targets := d.Ent.Notification.Query().Select("target").StringsX(ctx); len(targets) != 2 || targets[0] != "org-42" {
		t.Fatalf("queued for %v, want the targets' keys", targets)
	}

	disp := New(d, nil)
	for range 2 {
		if sent, err := disp.sendNext(ctx); err != nil || !sent {
			t.Fatalf("sendNext = %v, %v", sent, err)
		}
	}
	h, body := got()
	if h.Get("X-Org") != "42" || h.Get("X-Method") != "POST" {
		t.Errorf("headers = %v, want the target's, with POST", h)
	}
	if body["target"] != "org-42" || body["endpointKey"] != "fleet" {
		t.Errorf("body = %v", body)
	}
	if n := d.Ent.Notification.Query().CountX(ctx); n != 0 {
		t.Errorf("%d notifications left; the one for a deleted target should be dropped", n)
	}
}

// In restricted network mode, a target from the admin API isn't sent to a
// denied address, and a target from the config files is.
func TestDispatcherRestricted(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	ep := d.Ent.Endpoint.Create().SetKey("fleet").SetName("Fleet").SetType("push").SetIntervalSeconds(60).SetSpec([]byte("{}")).SaveX(ctx)
	url, got := capture(t, http.StatusOK)
	spec, _ := json.Marshal(config.AlertTarget{Type: "webhook", URL: url})
	d.Ent.AlertTarget.Create().SetKey("customer").SetSpec(spec).SetSource(alerttarget.SourceAPI).ExecX(ctx)
	d.Ent.AlertTarget.Create().SetKey("operator").SetSpec(spec).SetSource(alerttarget.SourceConfig).ExecX(ctx)

	tx, err := d.Ent.Tx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The operator's first: the claim takes the oldest event, and the
	// customer's would be retried at once with another test's backoff.
	evs := []Event{
		{Kind: Triggered, Target: "operator", EndpointKey: "fleet", At: ev.At},
		{Kind: Triggered, Target: "customer", EndpointKey: "fleet", At: ev.At},
	}
	if err := Enqueue(ctx, tx, ep.ID, evs); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	disp := New(d, nil)
	if disp.Guard, err = netguard.New(nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if sent, err := disp.sendNext(ctx); err != nil || !sent {
			t.Fatalf("sendNext = %v, %v", sent, err)
		}
	}
	if _, body := got(); body["target"] != "operator" {
		t.Errorf("sent %v, want only the config files' target", body)
	}
	left := d.Ent.Notification.Query().OnlyX(ctx)
	if left.Target != "customer" || left.LastError != netguard.ErrNotAllowed.Error() {
		t.Errorf("left %s with error %q", left.Target, left.LastError)
	}
}
