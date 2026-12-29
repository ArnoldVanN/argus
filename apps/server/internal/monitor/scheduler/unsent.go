package scheduler

import (
	"context"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
)

const (
	// MaxResultAge is how long after a check its result can still be reported.
	// Rollups are only recomputed for the last 2 hours.
	MaxResultAge  = time.Hour
	maxUnsent     = 50_000
	reportsAtOnce = 16
	reportRetry   = time.Second
	// How long no report may fail before argus counts as accepting results
	// again. Without it, a result argus always fails on would log that over and
	// over between the results it accepts.
	recoveredAfter = 10 * time.Second
)

// unsentResults holds the results argus doesn't have yet.
type unsentResults struct {
	mu sync.Mutex
	// By time.
	untried []*agentv1.ReportResultRequest
	// In the order they failed.
	failed []*agentv1.ReportResultRequest
	// Has a value while there may be results that no sender is looking for.
	added chan struct{}
	// When a result last failed or was lost. Zero once argus accepts results
	// again, which also resets endpointLogged and lost.
	failedAt       time.Time
	endpointLogged bool
	lost           int
	acceptedAt     time.Time
}

func checkedAt(r *agentv1.ReportResultRequest) time.Time { return r.CheckedAt.AsTime() }

// add keeps r, and drops the oldest result once there are too many.
func (u *unsentResults) add(r *agentv1.ReportResultRequest) {
	u.mu.Lock()
	defer u.mu.Unlock()
	i, _ := slices.BinarySearchFunc(u.untried, r, func(a, b *agentv1.ReportResultRequest) int {
		return checkedAt(a).Compare(checkedAt(b))
	})
	u.untried = slices.Insert(u.untried, i, r)
	if len(u.untried)+len(u.failed) > maxUnsent {
		if len(u.failed) > 0 && checkedAt(u.failed[0]).Before(checkedAt(u.untried[0])) {
			popFirst(&u.failed)
		} else {
			popFirst(&u.untried)
		}
		u.dropped()
	}
	u.wake()
}

// retry keeps r, which couldn't be reported, behind all other results.
func (u *unsentResults) retry(r *agentv1.ReportResultRequest) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.failed = append(u.failed, r)
	u.wake()
}

func popFirst(rs *[]*agentv1.ReportResultRequest) *agentv1.ReportResultRequest {
	r := (*rs)[0]
	(*rs)[0] = nil
	*rs = (*rs)[1:]
	return r
}

func (u *unsentResults) wake() {
	select {
	case u.added <- struct{}{}:
	default:
	}
}

// take removes and returns the newest untried result, so the endpoints' statuses
// are current again before their history is complete. Without untried results,
// it's the one whose last attempt was the longest ago. When there are none,
// take waits for one until ctx is done, and then returns nil.
func (u *unsentResults) take(ctx context.Context) *agentv1.ReportResultRequest {
	for {
		if r := u.pop(time.Now()); r != nil {
			return r
		}
		select {
		case <-ctx.Done():
			return u.pop(time.Now())
		case <-u.added:
		}
	}
}

func (u *unsentResults) pop(now time.Time) *agentv1.ReportResultRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	for len(u.untried)+len(u.failed) > 0 {
		var r *agentv1.ReportResultRequest
		if last := len(u.untried) - 1; last >= 0 {
			r = u.untried[last]
			u.untried = slices.Delete(u.untried, last, last+1)
		} else {
			r = popFirst(&u.failed)
		}
		if now.Sub(checkedAt(r)) > MaxResultAge {
			u.dropped()
			continue
		}
		if len(u.untried)+len(u.failed) > 0 {
			u.wake()
		}
		return r
	}
	return nil
}

// dropped counts a result that is lost, and logs the first.
func (u *unsentResults) dropped() {
	if u.lost == 0 {
		log.Warn().Stringer("maxAge", MaxResultAge).Int("maxResults", maxUnsent).Msg("dropping results that are too old or too many to keep")
	}
	u.lost++
	u.failedAt = time.Now()
}

// logOutcome logs when argus stops and starts accepting results, and when it
// only fails on some. prevAttempt is when r was sent before, if it was, and err
// is why argus didn't accept it now, or nil.
func (u *unsentResults) logOutcome(r *agentv1.ReportResultRequest, prevAttempt *timestamppb.Timestamp, err error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err == nil {
		u.acceptedAt = time.Now()
		if !u.failedAt.IsZero() && time.Since(u.failedAt) > recoveredAfter {
			log.Info().Int("lost", u.lost).Msg("argus accepts results again")
			u.failedAt, u.endpointLogged, u.lost = time.Time{}, false, 0
		}
		return
	}
	switch {
	case u.failedAt.IsZero():
		log.Warn().Err(err).Stringer("maxAge", MaxResultAge).Msg("can't report results to argus, keeping them to report later")
	case !u.endpointLogged && prevAttempt != nil && u.acceptedAt.After(prevAttempt.AsTime()):
		log.Warn().Err(err).Str("site", r.Site).Str("endpoint", r.Key).Msg("argus accepts other results, but not this endpoint's")
		u.endpointLogged = true
	}
	u.failedAt = time.Now()
}

// logStop logs how many results are lost now that the agent stops.
func (u *unsentResults) logStop() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if lost := u.lost + len(u.untried) + len(u.failed); lost > 0 {
		log.Warn().Int("lost", lost).Msg("agent stopped before argus accepted all results")
	}
}

// sendResults reports results to argus until ctx is done. Once stopping is done,
// it returns when no results are left or a report fails.
func (a *Agent) sendResults(ctx, stopping context.Context) {
	for r := a.unsent.take(stopping); r != nil; r = a.unsent.take(stopping) {
		rctx, cancel := context.WithTimeout(ctx, ReportTimeout)
		prevAttempt := r.SentAt
		r.SentAt = timestamppb.Now()
		_, err := a.Client.ReportResult(rctx, connect.NewRequest(r))
		cancel()
		if connect.CodeOf(err) == connect.CodeInvalidArgument {
			log.Error().Err(err).Str("site", r.Site).Str("endpoint", r.Key).Msg("argus refused a result")
			continue
		}
		if err != nil && stopping.Err() != nil {
			a.unsent.retry(r)
			return
		}
		a.unsent.logOutcome(r, prevAttempt, err)
		if err == nil {
			continue
		}
		a.unsent.retry(r)
		select {
		case <-stopping.Done():
		case <-time.After(reportRetry):
		}
	}
}
