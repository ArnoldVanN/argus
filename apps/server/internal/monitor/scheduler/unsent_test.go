package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1/agentv1connect"
)

func TestUnsentResults(t *testing.T) {
	now := time.Now()
	u := unsentResults{added: make(chan struct{}, 1)}
	for _, age := range []time.Duration{3 * time.Minute, time.Minute, MaxResultAge + time.Second, 2 * time.Minute} {
		u.add(&agentv1.ReportResultRequest{CheckedAt: timestamppb.New(now.Add(-age))})
	}
	take := func() *agentv1.ReportResultRequest {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		return u.take(ctx)
	}
	for want := time.Minute; want <= 3*time.Minute; want += time.Minute {
		if r := take(); r == nil || now.Sub(checkedAt(r)) != want {
			t.Fatalf("took %v, want the newest result, of %s ago", r, want)
		}
	}
	if r := take(); r != nil {
		t.Errorf("took the result of %s ago, which is too old", now.Sub(checkedAt(r)))
	}

	for i := range maxUnsent + 10 {
		u.add(&agentv1.ReportResultRequest{Slot: int64(i), CheckedAt: timestamppb.New(now.Add(time.Duration(i) * time.Millisecond))})
	}
	if len(u.untried) != maxUnsent || u.untried[0].Slot != 10 {
		t.Errorf("%d results are kept from slot %d, want the newest %d", len(u.untried), u.untried[0].Slot, maxUnsent)
	}
}

func TestRetriedResults(t *testing.T) {
	now := time.Now()
	u := unsentResults{added: make(chan struct{}, 1)}
	result := func(key string, age time.Duration) *agentv1.ReportResultRequest {
		return &agentv1.ReportResultRequest{Key: key, CheckedAt: timestamppb.New(now.Add(-age))}
	}
	u.retry(result("failed first", 2*time.Minute))
	u.retry(result("too old", MaxResultAge+time.Second))
	u.retry(result("failed last", time.Minute))
	u.add(result("untried", 3*time.Minute))
	for _, want := range []string{"untried", "failed first", "failed last"} {
		if r := u.pop(now); r == nil || r.Key != want {
			t.Fatalf("took %v, want the %q result", r, want)
		}
	}
	if r := u.pop(now); r != nil {
		t.Errorf("took the %q result", r.Key)
	}

	u.retry(result("oldest", 2*time.Minute))
	for range maxUnsent {
		u.add(result("newer", time.Minute))
	}
	if len(u.failed) != 0 || len(u.untried) != maxUnsent {
		t.Errorf("%d failed and %d untried results are kept, want only the newest %d", len(u.failed), len(u.untried), maxUnsent)
	}
	if u.lost != 2 {
		t.Errorf("%d results count as lost, want 2: one too old and one too many", u.lost)
	}
}

// captureLog returns what is logged until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	old := log.Logger
	t.Cleanup(func() { log.Logger = old })
	var out bytes.Buffer
	log.Logger = zerolog.New(zerolog.SyncWriter(&out))
	return &out
}

func TestReportOutcomeLog(t *testing.T) {
	out := captureLog(t)
	expect := func(step string, want ...string) {
		t.Helper()
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if out.Len() == 0 {
			lines = nil
		}
		ok := len(lines) == len(want)
		for i := range min(len(lines), len(want)) {
			ok = ok && strings.Contains(lines[i], want[i])
		}
		if !ok {
			t.Errorf("%s: logged %q, want %q", step, lines, want)
		}
		out.Reset()
	}
	u := unsentResults{added: make(chan struct{}, 1)}
	broken, web := &agentv1.ReportResultRequest{Site: "shop", Key: "broken"}, &agentv1.ReportResultRequest{Site: "shop", Key: "web"}
	err := errors.New("internal")
	u.logOutcome(web, nil, nil)
	expect("all is well")

	before := timestamppb.Now()
	for range 3 {
		u.logOutcome(broken, nil, err)
		u.logOutcome(web, before, err)
	}
	if strings.Contains(out.String(), "endpoint") {
		t.Errorf("an endpoint is named while argus accepts nothing:\n%s", out)
	}
	expect("outage", "can't report results")

	for range 3 {
		u.logOutcome(web, before, nil)
		u.logOutcome(broken, before, err)
	}
	expect("one endpoint fails", `"site":"shop","endpoint":"broken"`)

	old := &agentv1.ReportResultRequest{CheckedAt: timestamppb.New(time.Now().Add(-MaxResultAge - time.Second))}
	for range 3 {
		u.add(old)
		u.pop(time.Now())
	}
	expect("results are lost", "dropping results")

	u.failedAt = u.failedAt.Add(-recoveredAfter)
	u.logOutcome(web, nil, nil)
	u.logOutcome(web, nil, nil)
	expect("recovered", `"lost":3`)

	u.logOutcome(broken, nil, err)
	expect("next outage", "can't report results")
	u.failedAt = u.failedAt.Add(-recoveredAfter)
	u.logOutcome(web, nil, nil)
	expect("recovered without losses", `"lost":0`)
}

// failingFor accepts every result except those of one endpoint.
type failingFor struct {
	agentv1connect.AgentServiceClient
	endpoint string
	accepted chan string
	failed   chan string
}

func (c failingFor) ReportResult(_ context.Context, req *connect.Request[agentv1.ReportResultRequest]) (*connect.Response[agentv1.ReportResultResponse], error) {
	if req.Msg.Key == c.endpoint {
		c.failed <- req.Msg.Key
		return nil, connect.NewError(connect.CodeInternal, errors.New("broken"))
	}
	c.accepted <- req.Msg.Key
	return connect.NewResponse(&agentv1.ReportResultResponse{Stored: true}), nil
}

func TestFailedResultsWait(t *testing.T) {
	const good = 50
	c := failingFor{endpoint: "broken", accepted: make(chan string, good), failed: make(chan string, 1000)}
	a := NewAgent(c, "v1")
	for i := range reportsAtOnce + 4 {
		a.unsent.add(&agentv1.ReportResultRequest{Key: "broken", CheckedAt: timestamppb.New(time.Now().Add(-time.Duration(i) * time.Second))})
	}
	for i := range good {
		a.unsent.add(&agentv1.ReportResultRequest{Key: "web", CheckedAt: timestamppb.New(time.Now().Add(-time.Minute - time.Duration(i)*time.Second))})
	}
	ctx, cancel := context.WithCancel(context.Background())
	var senders sync.WaitGroup
	defer senders.Wait()
	defer cancel()
	for range reportsAtOnce {
		senders.Go(func() { a.sendResults(ctx, ctx) })
	}
	timeout := time.After(5 * reportRetry)
	for n := range good {
		select {
		case <-c.accepted:
		case <-timeout:
			t.Fatalf("argus got %d of %d results while it failed on newer ones", n, good)
		}
	}
}

func TestFailingEndpointLogged(t *testing.T) {
	out := captureLog(t)
	c := failingFor{endpoint: "broken", accepted: make(chan string, 1), failed: make(chan string, 1000)}
	a := NewAgent(c, "v1")
	a.unsent.add(&agentv1.ReportResultRequest{Key: "broken", CheckedAt: timestamppb.Now()})
	a.unsent.add(&agentv1.ReportResultRequest{Key: "web", CheckedAt: timestamppb.New(time.Now().Add(-time.Minute))})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { a.sendResults(ctx, ctx); close(done) }()
	for range 3 {
		<-c.failed
	}
	cancel()
	<-done
	if n := strings.Count(out.String(), `"endpoint":"broken"`); n != 1 || strings.Count(out.String(), "\n") != 2 {
		t.Errorf("want one line about the failure and one that names the endpoint, got:\n%s", out)
	}
}

type fakeArgus struct {
	agentv1connect.AgentServiceClient
	sync   func() error
	report func(context.Context) error
	leave  func()
}

func (c fakeArgus) Sync(context.Context, *connect.Request[agentv1.SyncRequest]) (*connect.Response[agentv1.SyncResponse], error) {
	return connect.NewResponse(&agentv1.SyncResponse{Unchanged: true}), c.sync()
}

func (c fakeArgus) ReportResult(ctx context.Context, _ *connect.Request[agentv1.ReportResultRequest]) (*connect.Response[agentv1.ReportResultResponse], error) {
	return connect.NewResponse(&agentv1.ReportResultResponse{}), c.report(ctx)
}

func (c fakeArgus) Leave(context.Context, *connect.Request[agentv1.LeaveRequest]) (*connect.Response[agentv1.LeaveResponse], error) {
	c.leave()
	return connect.NewResponse(&agentv1.LeaveResponse{}), nil
}

func TestAgentStop(t *testing.T) {
	const results = reportsAtOnce + 4
	revoked := connect.NewError(connect.CodeUnauthenticated, errors.New("revoked"))
	down := connect.NewError(connect.CodeUnavailable, errors.New("down"))
	answerAfter := func(d time.Duration) func(context.Context, bool) error {
		return func(ctx context.Context, _ bool) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	for name, tc := range map[string]struct {
		report  func(ctx context.Context, stopping bool) error
		revoked bool
		// How long a check that starts with the agent takes.
		check time.Duration
		// How long stopping takes.
		took time.Duration
		lost int
	}{
		"nothing left":  {report: answerAfter(0)},
		"slow answers":  {report: answerAfter(2 * time.Second), took: 3500 * time.Millisecond},
		"no answers":    {report: answerAfter(time.Hour), took: stopTimeout, lost: results},
		"argus is down": {report: func(context.Context, bool) error { return down }, lost: results},
		"argus is just back": {report: func(_ context.Context, stopping bool) error {
			if stopping {
				return nil
			}
			return down
		}},
		"the token's revoked": {report: func(context.Context, bool) error { return revoked }, revoked: true, lost: results},
		"a check still runs":  {report: answerAfter(0), check: 3 * time.Second, took: 2500 * time.Millisecond},
		"a check hangs":       {report: answerAfter(0), check: time.Hour, took: stopTimeout},
		"revoked mid-check":   {report: func(context.Context, bool) error { return revoked }, revoked: true, check: time.Hour, lost: results},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out := captureLog(t)
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				start := time.Now()
				var stored atomic.Int32
				var left time.Duration
				a := NewAgent(fakeArgus{
					sync: func() error {
						if tc.revoked {
							return revoked
						}
						return nil
					},
					report: func(rctx context.Context) error {
						err := tc.report(rctx, ctx.Err() != nil)
						if err == nil {
							stored.Add(1)
						}
						return err
					},
					leave: func() { left = time.Since(start) },
				}, "v1")
				wantStored := results - tc.lost
				if tc.check > 0 {
					a.reconcile(ctx, map[string]task{"slow": {run: func(ctx, _ context.Context) {
						select {
						case <-time.After(tc.check):
							a.unsent.add(&agentv1.ReportResultRequest{Key: "slow", CheckedAt: timestamppb.Now()})
						case <-ctx.Done():
						}
					}}})
					if tc.check < stopTimeout {
						wantStored++
					}
				}
				for range results {
					a.unsent.add(&agentv1.ReportResultRequest{Key: "web", CheckedAt: timestamppb.Now()})
				}
				if err := a.Run(ctx); (err != nil) != tc.revoked {
					t.Errorf("run = %v", err)
				}
				took := time.Since(start)
				if !tc.revoked {
					took -= 500 * time.Millisecond
				}
				if took != tc.took {
					t.Errorf("stopping took %s, want %s", took, tc.took)
				}
				if left != 500*time.Millisecond && !tc.revoked {
					t.Errorf("left after %s, want when it stops", left)
				}
				if n := int(stored.Load()); n != wantStored {
					t.Errorf("argus got %d results, want %d", n, wantStored)
				}
				want := fmt.Sprintf(`"lost":%d,`, tc.lost)
				if logged := strings.Contains(out.String(), "agent stopped before"); logged != (tc.lost > 0) || logged && !strings.Contains(out.String(), want) {
					t.Errorf("%d results are lost, but logged:\n%s", tc.lost, out)
				}
			})
		})
	}
}
