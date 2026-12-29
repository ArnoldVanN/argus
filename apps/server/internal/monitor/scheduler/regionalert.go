package scheduler

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/regionconnection"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	entworker "github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
)

// The web app's Regions page, regions.mdx in the docs and regions.proto repeat
// both limits.
const (
	// regionLostAfter leaves time to restart or upgrade a region's only agent.
	regionLostAfter = 2 * time.Minute
	// regionDegradedAfter is how long agents must be unable to check an endpoint
	// before the region is degraded, and able to check all of them before it no
	// longer is. It leaves time to upgrade the agents after argus.
	regionDegradedAfter = 5 * time.Minute
)

func (w *silenceWatch) checkRegions(ctx context.Context, now time.Time) error {
	all, err := w.regions.All(ctx)
	if err != nil {
		return err
	}
	if w.changing == nil {
		w.changing = map[string]time.Time{}
	}
	var errs []error
	var keys []string
	for _, r := range all {
		keys = append(keys, r.Key)
		if err := w.checkRegion(ctx, r, now); err != nil {
			errs = append(errs, fmt.Errorf("region %s: %w", r.Key, err))
		}
	}
	// A region that's created again starts without an alert.
	if _, err := w.db.Ent.RegionConnection.Delete().Where(regionconnection.RegionNotIn(keys...)).Exec(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// checkRegion alerts r's targets when r has had no agent for regionLostAfter or
// is degraded, and again once that's over. As with endpoints, a target added in
// between is alerted, and one removed in between isn't told that it's over.
func (w *silenceWatch) checkRegion(ctx context.Context, r config.Region, now time.Time) error {
	tx, err := w.db.Ent.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := tx.RegionConnection.Query().Where(regionconnection.Region(r.Key))
	q.Modify(func(sel *entsql.Selector) { sel.ForUpdate() })
	stored, err := q.Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return err
	}
	agents, err := tx.Worker.Query().
		Where(entworker.Region(r.Key), entworker.LastHeartbeatGT(now.Add(-LiveTimeout))).
		All(ctx)
	if err != nil {
		return err
	}
	connected := len(agents) > 0
	if stored == nil {
		if !connected {
			return nil
		}
		if err := tx.RegionConnection.Create().SetRegion(r.Key).SetLastSeenAt(now).
			OnConflictColumns(regionconnection.FieldRegion).Ignore().
			Exec(ctx); err != nil {
			return err
		}
		return tx.Commit()
	}

	var skipped []schema.SkippedEndpoint
	for _, a := range agents {
		skipped = append(skipped, a.Skipped...)
	}
	degraded := w.isDegraded(stored, connected, len(skipped) > 0, now)
	gone := now.Sub(stored.LastSeenAt)
	lost := !connected
	if lost && min(gone, now.Sub(w.started)) < regionLostAfter {
		return nil
	}

	targets := slices.Compact(slices.Sorted(slices.Values(r.AlertTargets)))
	var evs []notify.Event
	var degradedTargets []string
	for _, target := range targets {
		ev := notify.Event{Target: target, Region: r.Key, At: now}
		toldLost, toldDegraded := slices.Contains(stored.LostTargets, target), slices.Contains(stored.DegradedTargets, target)
		switch {
		case lost && !toldLost:
			ev.Kind, ev.Status = notify.Triggered, "down"
			ev.Error = fmt.Sprintf("no agent has been connected since %s, so argus receives no results from this region", stored.LastSeenAt.UTC().Format(time.RFC3339))
			if toldDegraded {
				ev.PreviousStatus = "degraded"
			}
		case !lost && toldLost:
			ev.Kind, ev.Status, ev.PreviousStatus = notify.Resolved, "up", "down"
			ev.DowntimeMs = gone.Milliseconds()
			if degraded {
				ev.Status, toldDegraded = "degraded", true
			}
		case !lost && degraded && !toldDegraded && len(skipped) > 0:
			ev.Kind, ev.Status, toldDegraded = notify.Triggered, "degraded", true
			ev.Error = fmt.Sprintf("its agents can't check %d of its endpoints, such as %s: %s. Run them with argus's version",
				len(skipped), skipped[0].Endpoint, skipped[0].Reason)
		case !lost && !degraded && toldDegraded:
			ev.Kind, ev.Status, ev.PreviousStatus, toldDegraded = notify.Resolved, "up", "degraded", false
		}
		if ev.Kind != "" {
			evs = append(evs, ev)
		}
		if toldDegraded {
			degradedTargets = append(degradedTargets, target)
		}
	}
	upd := tx.RegionConnection.UpdateOne(stored).SetLost(lost).SetDegraded(degraded).SetDegradedTargets(degradedTargets)
	if lost {
		upd.SetLostTargets(targets)
	} else {
		upd.SetLastSeenAt(now).ClearLostTargets()
	}
	if err := upd.Exec(ctx); err != nil {
		return err
	}
	if err := notify.EnqueueRegion(ctx, tx, r.Key, evs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	l := log.With().Str("region", r.Key).Strs("alertTargets", targets).Logger()
	switch {
	case lost && !stored.Lost:
		l.Warn().Time("lastSeenAt", stored.LastSeenAt).Msg("a region has no agent connected, so argus receives no results from it")
	case !lost && stored.Lost:
		l.Info().Dur("gone", gone).Msg("a region has an agent again")
	}
	switch {
	case degraded && !stored.Degraded:
		l.Warn().Int("endpoints", len(skipped)).Msg("a region's agents can't check some of its endpoints")
	case !degraded && stored.Degraded:
		l.Info().Msg("a region's agents can check all of its endpoints again")
	}
	return nil
}

// isDegraded returns whether the region is degraded, which only changes once
// its agents have been in the other state for regionDegradedAfter. A region
// without agents keeps its state, since only they know what they can't check.
func (w *silenceWatch) isDegraded(stored *ent.RegionConnection, connected, skipping bool, now time.Time) bool {
	if !connected || skipping == stored.Degraded {
		delete(w.changing, stored.Region)
		return stored.Degraded
	}
	since, ok := w.changing[stored.Region]
	if !ok {
		w.changing[stored.Region], since = now, now
	}
	if now.Sub(since) < regionDegradedAfter {
		return stored.Degraded
	}
	delete(w.changing, stored.Region)
	return skipping
}
