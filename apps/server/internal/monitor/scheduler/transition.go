package scheduler

import (
	"slices"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
)

// state is the part of EndpointState a result changes.
type state struct {
	Status    string
	Triggered []bool
	ChangedAt time.Time
}

// regionState is the part of RegionState a result changes.
type regionState struct {
	Status    string
	Failures  int
	Successes int
	// Per alert index: past the alert's failure threshold, and not yet back
	// past its success threshold.
	Failing []bool
}

// presence is whether a region's state counts toward the quorum.
type presence int

const (
	// No recent result. Only counts if it was failing during an outage that
	// is still ongoing.
	silent presence = iota
	// No recent result yet, but one is expected soon.
	pending
	reporting
)

type otherRegion struct {
	regionState
	Presence presence
}

// nextRegion applies one result to the state of the region it's from.
// triggered is the endpoint's alerts before the result: a new region starts
// as failing for those, so it only helps resolve an alert once it's past the
// alert's success threshold.
func nextRegion(prev regionState, triggered []bool, out checker.Outcome, spec *config.Endpoint) regionState {
	updated := regionState{Status: prev.Status, Failures: prev.Failures, Successes: prev.Successes}
	updated.Failing = make([]bool, len(spec.Alerts))
	if prev.Status == "unknown" && prev.Failures == 0 && prev.Successes == 0 {
		copy(updated.Failing, triggered)
	} else {
		copy(updated.Failing, prev.Failing)
	}

	if out.Success {
		updated.Successes++
		updated.Failures = 0
		if updated.Successes >= spec.SuccessThreshold {
			updated.Status = "up"
		}
	} else {
		updated.Failures++
		updated.Successes = 0
		if updated.Failures >= spec.FailureThreshold {
			updated.Status = "down"
		}
	}
	for i, a := range spec.Alerts {
		switch {
		case !out.Success && updated.Failures >= a.FailureThreshold:
			updated.Failing[i] = true
		case out.Success && updated.Successes >= a.SuccessThreshold:
			updated.Failing[i] = false
		}
	}
	return updated
}

// quorumFailing reports whether enough regions match bad for the endpoint to
// count as failing. ongoing is whether it already does. A failing region that
// went silent then still counts as failing, until every region still
// reporting is healthy.
func quorumFailing(spec *config.Endpoint, cur regionState, others []otherRegion, ongoing bool, bad func(regionState) bool) bool {
	total, failing := 0, 0
	unhealthy, waiting := false, false
	for _, r := range append([]otherRegion{{cur, reporting}}, others...) {
		isBad := bad(r.regionState)
		switch r.Presence {
		case reporting:
			unhealthy = unhealthy || isBad
		case pending:
			waiting = true
			isBad = isBad && ongoing
		case silent:
			if !isBad || !ongoing {
				continue
			}
		}
		total++
		if isBad {
			failing++
		}
	}
	if !unhealthy && !waiting {
		return false
	}
	return failing >= spec.RegionQuorum(total)
}

// roundQuorum returns how many regions have to fail in a slot for the endpoint
// to count as failed in it. others are the regions besides the one that just
// reported. During an outage, a failing region without a recent result already
// counts as failed, as in quorumFailing. It returns 0 when pending regions
// keep the endpoint down whatever the others report.
func roundQuorum(spec *config.Endpoint, others []otherRegion, outage bool) int {
	total, alreadyFailing, required := 1, 0, 1
	for _, r := range others {
		failing := outage && r.Presence != reporting && r.Status == "down"
		if r.Presence == silent && !failing {
			continue
		}
		total++
		if failing {
			alreadyFailing++
			if r.Presence == pending {
				required = 0
			}
		}
	}
	return max(required, spec.RegionQuorum(total)-alreadyFailing)
}

// next returns the endpoint's state after the result out, and the alerts that
// triggers or resolves. cur is the state of the region out came from, with out
// already applied. It's pure so the threshold logic can be tested without a
// database.
func next(prev state, cur regionState, others []otherRegion, out checker.Outcome, spec *config.Endpoint) (state, []notify.Event) {
	checkPassed, at := out.Success, out.CheckedAt
	updated := state{Status: prev.Status, ChangedAt: prev.ChangedAt}
	updated.Triggered = make([]bool, len(spec.Alerts))
	copy(updated.Triggered, prev.Triggered)

	anyUp := cur.Status == "up" || slices.ContainsFunc(others, func(r otherRegion) bool {
		return r.Presence == reporting && r.Status == "up"
	})
	wasFailing := prev.Status == "down" || prev.Status == "disrupted"
	anyDown := cur.Status == "down" || slices.ContainsFunc(others, func(r otherRegion) bool {
		return r.Status == "down" && (r.Presence == reporting || r.Presence == pending && wasFailing)
	})
	switch {
	case quorumFailing(spec, cur, others, prev.Status == "down", func(r regionState) bool { return r.Status == "down" }):
		updated.Status = "down"
	case anyDown:
		updated.Status = "disrupted"
	case anyUp:
		updated.Status = "up"
	}
	if updated.Status != prev.Status {
		updated.ChangedAt = at
	}

	var events []notify.Event
	for i, a := range spec.Alerts {
		enoughRegionsFailing := quorumFailing(spec, cur, others, updated.Triggered[i], func(r regionState) bool {
			return i < len(r.Failing) && r.Failing[i]
		})
		ev := notify.Event{
			Target:       a.Target,
			EndpointKey:  spec.Key,
			EndpointName: spec.Name,
			Site:         spec.Site,
			Description:  a.Description,
			At:           at,
			URL:          spec.URL,
		}
		// The alert's error comes from out, so only a failed check triggers it.
		// Only a passing one resolves it, so a failure never sends a resolve.
		switch {
		case !updated.Triggered[i] && !checkPassed && enoughRegionsFailing:
			updated.Triggered[i] = true
			ev.Kind, ev.Error = notify.Triggered, out.Error
			ev.FailedConditions, ev.Failures = out.Failed, cur.Failures
			events = append(events, ev)
		case updated.Triggered[i] && checkPassed && !enoughRegionsFailing:
			updated.Triggered[i] = false
			if a.ResolvedEnabled() {
				ev.Kind = notify.Resolved
				ev.Disrupted = updated.Status == "disrupted"
				// Unknown if the endpoint stopped being down before this alert
				// resolved, as ChangedAt has moved on.
				if prev.Status == "down" && !prev.ChangedAt.IsZero() {
					ev.DownSince = &prev.ChangedAt
				}
				events = append(events, ev)
			}
		}
	}
	return updated, events
}
