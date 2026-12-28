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
	Status string
	// Per alert index: the status it's triggered for, empty while it isn't.
	Triggered []string
	// Per alert index: how long the endpoint has been down, without
	// maintenance, since the alert was last resolved for that. Kept while the
	// endpoint is down or the alert is triggered for that.
	Downtimes []time.Duration
}

// regionState is the part of RegionState a result changes. Successes include
// degraded checks. Unhealthy counts failed and degraded checks, Healthy the
// others.
type regionState struct {
	Status    string
	Failures  int
	Successes int
	Unhealthy int
	Healthy   int
	// Per alert index: the region's status by the alert's thresholds.
	AlertStatuses []string
}

// severity orders the statuses an alert is sent for. It's -1 for any other
// status.
func severity(status string) int {
	return slices.Index([]string{"degraded", "disrupted", "down"}, status)
}

func isDown(status string) bool { return status == "down" }

func isUnhealthy(status string) bool { return status == "down" || status == "degraded" }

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
// with the status they were sent for, so it only helps resolve an alert once
// it's past the alert's success threshold.
func nextRegion(prev regionState, triggered []string, out checker.Outcome, spec *config.Endpoint) regionState {
	updated := prev
	updated.AlertStatuses = make([]string, len(spec.Alerts))
	if prev.Status == "unknown" && prev.Failures == 0 && prev.Successes == 0 {
		for i := range min(len(triggered), len(spec.Alerts)) {
			// A disrupted alert resolves without the new region.
			if triggered[i] != "disrupted" {
				updated.AlertStatuses[i] = triggered[i]
			}
		}
	} else {
		copy(updated.AlertStatuses, prev.AlertStatuses)
	}

	if out.Success {
		updated.Successes++
		updated.Failures = 0
	} else {
		updated.Failures++
		updated.Successes = 0
	}
	if out.Success && !out.Degraded {
		updated.Healthy++
		updated.Unhealthy = 0
	} else {
		updated.Unhealthy++
		updated.Healthy = 0
	}

	updated.Status = updated.statusAfter(prev.Status, spec.FailureThreshold, spec.SuccessThreshold)
	for i, a := range spec.Alerts {
		updated.AlertStatuses[i] = updated.statusAfter(updated.AlertStatuses[i], a.FailureThreshold, a.SuccessThreshold)
	}
	return updated
}

// statusAfter returns the status r's counts lead to from prev, which stays
// until enough checks in a row say otherwise. A mix of failed and degraded
// checks counts as degraded.
func (r regionState) statusAfter(prev string, failureThreshold, successThreshold int) string {
	recovered := r.Successes > 0 && r.Successes >= successThreshold
	switch {
	case r.Failures > 0 && r.Failures >= failureThreshold:
		return "down"
	case r.Healthy > 0 && r.Healthy >= successThreshold:
		return "up"
	case prev == "down" && recovered:
		return "degraded"
	case prev != "down" && r.Unhealthy > 0 && r.Unhealthy >= failureThreshold:
		return "degraded"
	}
	return prev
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

// anyRegion reports whether at least one region matches. ongoing is whether one
// already did. A matching region without a recent result then still counts
// while its next result is pending.
func anyRegion(cur regionState, others []otherRegion, ongoing bool, matches func(regionState) bool) bool {
	return matches(cur) || slices.ContainsFunc(others, func(r otherRegion) bool {
		return matches(r.regionState) && (r.Presence == reporting || r.Presence == pending && ongoing)
	})
}

// alertStatus returns the worst status that a, spec's alert i, covers and that the
// regions are in by its thresholds, or an empty string without one. sent is
// the status the alert was last sent for.
func alertStatus(spec *config.Endpoint, a config.Alert, i int, cur regionState, others []otherRegion, sent string) string {
	matches := func(status func(string) bool) func(regionState) bool {
		return func(r regionState) bool { return i < len(r.AlertStatuses) && status(r.AlertStatuses[i]) }
	}
	switch {
	case quorumFailing(spec, cur, others, sent == "down", matches(isDown)):
		return "down"
	case a.SendOnDisrupted && anyRegion(cur, others, sent == "down" || sent == "disrupted", matches(isDown)):
		return "disrupted"
	case a.DegradedEnabled() && quorumFailing(spec, cur, others, sent != "", matches(isUnhealthy)):
		return "degraded"
	}
	return ""
}

// covers reports whether a is sent for status.
func covers(a config.Alert, status string) bool {
	switch status {
	case "degraded":
		return a.DegradedEnabled()
	case "disrupted":
		return a.SendOnDisrupted
	}
	return true
}

// next returns the endpoint's state after the result out, and the alerts that
// triggers or resolves. cur is the state of the region out came from, with out
// already applied. It's pure so the threshold logic can be tested without a
// database.
func next(prev state, cur regionState, others []otherRegion, out checker.Outcome, spec *config.Endpoint) (state, []notify.Event) {
	updated := state{Status: prev.Status, Downtimes: make([]time.Duration, len(spec.Alerts))}
	copy(updated.Downtimes, prev.Downtimes)
	updated.Triggered = make([]string, len(spec.Alerts))
	copy(updated.Triggered, prev.Triggered)

	down := func(r regionState) bool { return isDown(r.Status) }
	unhealthy := func(r regionState) bool { return isUnhealthy(r.Status) }
	reachable := func(r regionState) bool { return r.Status == "up" || r.Status == "degraded" }
	switch {
	case quorumFailing(spec, cur, others, prev.Status == "down", down):
		updated.Status = "down"
	case anyRegion(cur, others, prev.Status == "down" || prev.Status == "disrupted", down):
		updated.Status = "disrupted"
	case quorumFailing(spec, cur, others, severity(prev.Status) >= 0, unhealthy):
		updated.Status = "degraded"
	case anyRegion(cur, others, false, reachable):
		updated.Status = "up"
	}

	var events []notify.Event
	for i, a := range spec.Alerts {
		sent := updated.Triggered[i]
		status := alertStatus(spec, a, i, cur, others, sent)
		ev := notify.Event{
			Target:         a.Target,
			EndpointKey:    spec.Key,
			EndpointName:   spec.Name,
			Site:           spec.Site,
			Description:    a.Description,
			At:             out.CheckedAt,
			URL:            spec.URL,
			Status:         status,
			PreviousStatus: sent,
		}
		// The alert's error comes from out, so only a check that's as bad as
		// the alert triggers it. Only a passing one resolves it, fully or to a
		// less severe status, so a failure never sends a resolve.
		checkFailed, failures := !out.Success, cur.Failures
		if status == "degraded" {
			checkFailed, failures = checkFailed || out.Degraded, cur.Unhealthy
		}
		checkPassed := out.Success && (status != "" || !out.Degraded || !a.DegradedEnabled())
		switch {
		case severity(status) > severity(sent) && checkFailed:
			updated.Triggered[i] = status
			ev.Kind, ev.Error = notify.Triggered, out.Error
			ev.FailedConditions, ev.Failures = out.Failed, failures
			events = append(events, ev)
		case severity(status) < severity(sent) && checkPassed:
			updated.Triggered[i] = status
			// Disabling a status in the alert's settings isn't a recovery.
			coversAll := a
			coversAll.SendOnDegraded, coversAll.SendOnDisrupted = nil, true
			optedOut := !covers(a, sent) && severity(alertStatus(spec, coversAll, i, cur, others, sent)) >= severity(sent)
			if a.ResolvedEnabled() && !optedOut {
				ev.Kind = notify.Resolved
				if severity(updated.Status) >= severity(status) {
					ev.Status = updated.Status
				}
				if isDown(sent) {
					ev.DowntimeMs = updated.Downtimes[i].Milliseconds()
				}
				events = append(events, ev)
			}
			updated.Downtimes[i] = 0
		}
		if !isDown(updated.Status) && !isDown(updated.Triggered[i]) {
			updated.Downtimes[i] = 0
		}
	}
	return updated, events
}
