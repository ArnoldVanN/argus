package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	entsql "entgo.io/ent/dialect/sql"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/regionstate"
	"github.com/ArnoldVanN/argus/apps/server/ent/result"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/maintenance"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/notify"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/events"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/rounds"
)

// Recorder stores results and applies state transitions.
type Recorder struct {
	DB     *db.DB
	Notify *notify.Dispatcher
	// Created on first use when nil.
	Maintenance *maintenance.Cache

	once sync.Once
}

func (r *Recorder) windows(ctx context.Context) *maintenance.Set {
	r.once.Do(func() {
		if r.Maintenance == nil {
			r.Maintenance = maintenance.NewCache(r.DB.Ent)
		}
	})
	return r.Maintenance.Get(ctx)
}

// maxText limits the bytes of an error or failed condition, which can quote a
// response.
const maxText = 1000

// regionResult is the outcome of one region's check in a slot, and what the
// recorder needs to apply it.
type regionResult struct {
	EndpointID    int
	Spec          *config.Endpoint
	Region        string
	Slot          int64
	Outcome       checker.Outcome
	ResumedAt     *time.Time
	Windows       *maintenance.Set
	InMaintenance bool
	// Too old to say anything about the endpoint's current status.
	Late bool
}

// Record stores out, checked from region, for slot and updates the
// endpoint's state. It returns false if another worker already stored the
// region's result for this slot, in which case nothing else happens: the
// counters and alerts only move once per slot and region. It also returns
// false while the endpoint is paused, and for a check that started before its
// last resume.
//
// A result during a maintenance window is stored, flagged, but leaves the
// state and alerts alone.
func (r *Recorder) Record(ctx context.Context, endpointID int, spec *config.Endpoint, region string, slot int64, out checker.Outcome) (bool, error) {
	return r.record(ctx, endpointID, spec, region, slot, out, false)
}

// RecordLate is Record for a check that ran a while ago. Its result only
// changes the endpoint's history.
func (r *Recorder) RecordLate(ctx context.Context, endpointID int, spec *config.Endpoint, region string, slot int64, out checker.Outcome) (bool, error) {
	return r.record(ctx, endpointID, spec, region, slot, out, true)
}

func (r *Recorder) record(ctx context.Context, endpointID int, spec *config.Endpoint, region string, slot int64, out checker.Outcome, late bool) (bool, error) {
	ep, err := r.DB.Ent.Endpoint.Query().
		Where(endpoint.ID(endpointID)).
		Select(endpoint.FieldPaused, endpoint.FieldResumedAt, endpoint.FieldSite).
		Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read endpoint: %w", err)
	}
	if ep.Paused || (ep.ResumedAt != nil && out.CheckedAt.Before(*ep.ResumedAt)) {
		return false, nil
	}

	out.Error = db.Text(out.Error, maxText)
	out.Failed = slices.Clone(out.Failed)
	for i, f := range out.Failed {
		out.Failed[i] = db.Text(f, maxText)
	}

	windows := r.windows(ctx)
	update, err := r.apply(ctx, regionResult{
		EndpointID:    endpointID,
		Spec:          spec,
		Region:        region,
		Slot:          slot,
		Outcome:       out,
		ResumedAt:     ep.ResumedAt,
		Windows:       windows,
		InMaintenance: windows.Active(config.Ref(spec.Site, spec.Key), out.CheckedAt),
		Late:          late,
	})
	return update != nil, err
}

// apply stores res, applies it to the endpoint's state, queues the alerts it
// triggers or resolves and publishes the update, in one transaction. It locks the state row, which
// also covers the endpoint's region states, so concurrent results are applied
// one after the other. It returns nil if the region already has a result for
// the slot, or if the endpoint no longer exists.
//
// The first result after a resume starts from a fresh state. Counters and
// alerts from before the pause would otherwise fire on one failure, or send
// a resolve for an outage that ended long ago.
//
// A result during maintenance leaves the status, counters and alerts alone.
// A region's first result after it restarts its failure and success counts
// but keeps the status and triggered alerts. An alert that fired before the
// window still resolves after it, with the downtime outside the window, and
// one that's still failing doesn't fire again.
//
// A late result, or one older than the region's last, is only stored.
func (r *Recorder) apply(ctx context.Context, res regionResult) (*events.Update, error) {
	tx, err := r.DB.Ent.Tx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	exists, err := lockEndpoint(ctx, tx, res.EndpointID)
	if err != nil || !exists {
		return nil, err
	}
	st, err := lockState(ctx, tx, res.EndpointID)
	if err != nil {
		return nil, err
	}
	regions, err := loadRegions(ctx, tx, res.EndpointID)
	if err != nil {
		return nil, err
	}

	prev := state{
		Status:    string(st.Status),
		Triggered: matchAlerts(st.TriggeredAlerts, st.AlertTargets, res.Spec.Alerts),
		Downtimes: matchAlerts(st.Downtimes, st.AlertTargets, res.Spec.Alerts),
	}
	if resumed(st.LastCheckedAt, res.ResumedAt) {
		prev = state{Status: string(endpointstate.StatusUnknown)}
	}
	prevRegion := regions[res.Region]
	if res.Late || (prevRegion != nil && prevRegion.LastCheckedAt.After(res.Outcome.CheckedAt)) {
		return storeLate(ctx, tx, res, prev.Status)
	}
	cur := regionState{Status: string(regionstate.StatusUnknown)}
	if prevRegion != nil && !resumed(&prevRegion.LastCheckedAt, res.ResumedAt) {
		cur = toRegionState(prevRegion, res.Spec.Alerts)
	}
	others, awaited := otherRegions(res.Spec, res.Region, regions, st, res.Outcome.CheckedAt, res.ResumedAt)

	quorum := roundQuorum(res.Spec, others, prev.Status == string(endpointstate.StatusDown))
	round, err := storeResult(ctx, tx, res, quorum)
	if err != nil || round == nil {
		return nil, err
	}

	if isDown(prev.Status) {
		from, to := *st.LastCheckedAt, res.Outcome.CheckedAt
		down := max(0, to.Sub(from)-res.Windows.Overlap(config.Ref(res.Spec.Site, res.Spec.Key), from, to))
		for i := range prev.Downtimes {
			prev.Downtimes[i] += down
		}
	}

	updated, evs := prev, []notify.Event(nil)
	if !res.InMaintenance {
		if prevRegion != nil && prevRegion.Maintenance {
			cur.Failures, cur.Successes, cur.Unhealthy, cur.Healthy = 0, 0, 0, 0
		}
		cur = nextRegion(cur, prev.Triggered, res.Outcome, res.Spec)
		updated, evs = next(prev, cur, others, res.Outcome, res.Spec)
	}

	if err := saveState(ctx, tx, res, st, updated, awaited); err != nil {
		return nil, err
	}
	if err := saveRegion(ctx, tx, res, prevRegion, cur); err != nil {
		return nil, err
	}
	if err := notify.Enqueue(ctx, tx, res.EndpointID, evs); err != nil {
		return nil, err
	}
	update := liveUpdate(res, updated.Status, *round)
	if err := events.Publish(ctx, tx, *update); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("update state: %w", err)
	}

	if updated.Status != prev.Status {
		log.Info().Str("endpoint", res.Spec.Key).Str("from", prev.Status).Str("to", updated.Status).Msg("status changed")
	}
	if len(evs) > 0 {
		r.Notify.Wake()
	}
	return update, nil
}

// storeLate stores res without applying it. status is the endpoint's.
func storeLate(ctx context.Context, tx *ent.Tx, res regionResult, status string) (*events.Update, error) {
	reported, err := tx.Result.Query().Where(result.EndpointID(res.EndpointID), result.Slot(res.Slot)).Count(ctx)
	if err != nil {
		return nil, fmt.Errorf("count results: %w", err)
	}
	round, err := storeResult(ctx, tx, res, res.Spec.RegionQuorum(reported+1))
	if err != nil || round == nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store late result: %w", err)
	}
	return liveUpdate(res, status, *round), nil
}

func liveUpdate(res regionResult, status string, round rounds.Counts) *events.Update {
	if res.InMaintenance {
		status = statusMaintenance
	}
	return &events.Update{
		Key:            config.Ref(res.Spec.Site, res.Spec.Key),
		Status:         status,
		Slot:           res.Slot,
		Checks:         round.Checks,
		Successes:      round.Successes,
		Maintenance:    round.Maintenance,
		CheckedAt:      res.Outcome.CheckedAt,
		ResponseTimeMs: res.Outcome.ResponseTime.Milliseconds(),
	}
}

// storeResult stores res and returns what the results of its slot now count as,
// or nil if the region already has a result for the slot.
func storeResult(ctx context.Context, tx *ent.Tx, res regionResult, quorum int) (*rounds.Counts, error) {
	err := tx.Result.Create().
		SetEndpointID(res.EndpointID).
		SetSlot(res.Slot).
		SetRegion(res.Region).
		SetQuorum(quorum).
		SetCheckedAt(res.Outcome.CheckedAt).
		SetSuccess(res.Outcome.Success).
		SetResponseTimeMs(res.Outcome.ResponseTime.Milliseconds()).
		SetError(res.Outcome.Error).
		SetConditions(res.Outcome.Conditions).
		SetMaintenance(res.InMaintenance).
		OnConflict(entsql.ConflictColumns(result.FieldEndpointID, result.FieldSlot, result.FieldRegion)).
		DoNothing().
		Exec(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("insert result: %w", err)
	}
	round, err := rounds.Count(ctx, tx, res.EndpointID, res.Slot)
	if err != nil {
		return nil, err
	}
	return &round, nil
}

// saveState replaces stored with updated. The last check is kept if it's newer
// than res.
func saveState(ctx context.Context, tx *ent.Tx, res regionResult, stored *ent.EndpointState, updated state, awaited map[string]time.Time) error {
	out := res.Outcome
	upd := tx.EndpointState.UpdateOne(stored).
		SetStatus(endpointstate.Status(updated.Status)).
		SetAlertTargets(alertTargets(res.Spec.Alerts)).
		SetTriggeredAlerts(orEmpty(updated.Triggered)).
		SetDowntimes(orEmpty(updated.Downtimes)).
		SetAwaitedRegions(awaited)
	if stored.LastCheckedAt == nil || !out.CheckedAt.Before(*stored.LastCheckedAt) {
		upd.SetLastCheckedAt(out.CheckedAt).
			SetLastResponseTimeMs(out.ResponseTime.Milliseconds()).
			SetLastError(out.Error)
	}
	if err := upd.Exec(ctx); err != nil {
		return fmt.Errorf("update state: %w", err)
	}
	return nil
}

// silentAfter is how long after its last result a region stops counting
// toward the quorum: two missed checks.
func silentAfter(spec *config.Endpoint) time.Duration {
	return 2*(spec.Interval.D()+spec.Grace.D()) + spec.Timeout.D() + LiveTimeout
}

// otherRegions returns spec's regions besides region as of now, and since
// when each region without a recent result has been awaited.
//
// A region is awaited when it's new or when no region at all reported for a
// while, as after argus was down. It then has silentAfter to report before
// the quorum drops, so whichever region reports first can't take the
// endpoint down alone. An expired entry is kept, or a region that never
// reports would be awaited again on every result.
func otherRegions(spec *config.Endpoint, region string, regions map[string]*ent.RegionState, st *ent.EndpointState, now time.Time, resumedAt *time.Time) ([]otherRegion, map[string]time.Time) {
	silent := silentAfter(spec)
	// One interval less than silent: the other regions' last results can be
	// that much older than the endpoint's.
	restarted := st.LastCheckedAt == nil || resumed(st.LastCheckedAt, resumedAt) ||
		now.Sub(*st.LastCheckedAt) > silent-spec.Interval.D()

	var others []otherRegion
	awaited := map[string]time.Time{}
	for _, name := range spec.CheckRegions() {
		if name == region {
			continue
		}
		o := otherRegion{regionState: regionState{Status: string(regionstate.StatusUnknown)}}
		rs := regions[name]
		known := rs != nil && !resumed(&rs.LastCheckedAt, resumedAt)
		if known {
			o.regionState = toRegionState(rs, spec.Alerts)
		}
		if known && now.Sub(rs.LastCheckedAt) < silent {
			o.Presence = reporting
		} else {
			since, ok := st.AwaitedRegions[name]
			if restarted || (!known && !ok) {
				since, ok = now, true
			}
			if ok {
				awaited[name] = since
				if now.Sub(since) < silent {
					o.Presence = pending
				}
			}
		}
		others = append(others, o)
	}
	return others, awaited
}

func toRegionState(rs *ent.RegionState, alerts []config.Alert) regionState {
	return regionState{
		Status:        string(rs.Status),
		Failures:      rs.ConsecutiveFailures,
		Successes:     rs.ConsecutiveSuccesses,
		Unhealthy:     rs.ConsecutiveUnhealthy,
		Healthy:       rs.ConsecutiveHealthy,
		AlertStatuses: matchAlerts(rs.AlertStatuses, rs.AlertTargets, alerts),
	}
}

func alertTargets(alerts []config.Alert) []string {
	targets := make([]string, len(alerts))
	for i, a := range alerts {
		targets[i] = a.Target
	}
	return targets
}

// matchAlerts reorders stored, whose values belong to the alerts that had
// targets, to match alerts. A new alert gets the zero value. Alerts with the
// same target are matched in order, as nothing else identifies them.
func matchAlerts[T any](stored []T, targets []string, alerts []config.Alert) []T {
	byTarget := map[string][]T{}
	for i := range min(len(stored), len(targets)) {
		byTarget[targets[i]] = append(byTarget[targets[i]], stored[i])
	}
	matched := make([]T, len(alerts))
	for i, a := range alerts {
		if values := byTarget[a.Target]; len(values) > 0 {
			matched[i], byTarget[a.Target] = values[0], values[1:]
		}
	}
	return matched
}

// orEmpty keeps an upsert or a JSON column from treating nil values as unset.
func orEmpty[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// saveRegion replaces stored, which is nil for a new region, with updated. The
// last check is kept if it's newer than res.
func saveRegion(ctx context.Context, tx *ent.Tx, res regionResult, stored *ent.RegionState, updated regionState) error {
	out := res.Outcome
	at, rt, msg := out.CheckedAt, out.ResponseTime.Milliseconds(), out.Error
	if stored != nil && stored.LastCheckedAt.After(at) {
		at, rt, msg = stored.LastCheckedAt, stored.LastResponseTimeMs, stored.LastError
	}
	err := tx.RegionState.Create().
		SetEndpointID(res.EndpointID).
		SetRegion(res.Region).
		SetStatus(regionstate.Status(updated.Status)).
		SetConsecutiveFailures(updated.Failures).
		SetConsecutiveSuccesses(updated.Successes).
		SetConsecutiveUnhealthy(updated.Unhealthy).
		SetConsecutiveHealthy(updated.Healthy).
		SetAlertTargets(alertTargets(res.Spec.Alerts)).
		SetAlertStatuses(orEmpty(updated.AlertStatuses)).
		SetLastCheckedAt(at).
		SetLastResponseTimeMs(rt).
		SetLastError(msg).
		SetMaintenance(res.InMaintenance).
		OnConflictColumns(regionstate.FieldEndpointID, regionstate.FieldRegion).
		UpdateNewValues().
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("save region state: %w", err)
	}
	return nil
}

// statusMaintenance is the live status sent for a result during maintenance.
// It's never stored: the state keeps its status from before the window.
const statusMaintenance = "maintenance"

// resumed reports whether the endpoint was resumed after lastChecked. A nil
// lastChecked counts as before any resume.
func resumed(lastChecked, resumedAt *time.Time) bool {
	return resumedAt != nil && (lastChecked == nil || lastChecked.Before(*resumedAt))
}

// lockEndpoint keeps the endpoint from being deleted until tx ends, and reports
// whether it exists. Lock it before its state: a delete locks the two in that
// order, so the other way around they can deadlock.
func lockEndpoint(ctx context.Context, tx *ent.Tx, endpointID int) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT 1 FROM endpoints WHERE id = $1 FOR KEY SHARE`, endpointID)
	if err != nil {
		return false, fmt.Errorf("lock endpoint: %w", err)
	}
	defer rows.Close()
	exists := rows.Next()
	return exists, rows.Err()
}

// lockState locks and returns the endpoint's state, created if missing.
func lockState(ctx context.Context, tx *ent.Tx, endpointID int) (*ent.EndpointState, error) {
	q := tx.EndpointState.Query().Where(endpointstate.EndpointID(endpointID))
	q.Modify(func(s *entsql.Selector) { s.ForUpdate() })
	st, err := q.Clone().Only(ctx)
	if ent.IsNotFound(err) {
		err = tx.EndpointState.Create().
			SetEndpointID(endpointID).
			OnConflict(entsql.ConflictColumns(endpointstate.FieldEndpointID)).
			DoNothing().
			Exec(ctx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("create state: %w", err)
		}
		st, err = q.Only(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("lock state: %w", err)
	}
	return st, nil
}

// loadRegions returns the endpoint's region states by region. It deletes
// those of regions the endpoint no longer has, so a region that's added back
// later doesn't continue from its old counts. A check can finish after its
// endpoint changed, so the spec it ran with may not have the current regions.
func loadRegions(ctx context.Context, tx *ent.Tx, endpointID int) (map[string]*ent.RegionState, error) {
	if _, err := tx.ExecContext(ctx, `
DELETE FROM region_states s USING endpoints e
WHERE s.endpoint_id = $1 AND e.id = $1 AND NOT e.regions ? s.region`, endpointID); err != nil {
		return nil, fmt.Errorf("delete old region states: %w", err)
	}
	rows, err := tx.RegionState.Query().Where(regionstate.EndpointID(endpointID)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("read region states: %w", err)
	}
	regions := make(map[string]*ent.RegionState, len(rows))
	for _, rs := range rows {
		regions[rs.Region] = rs
	}
	return regions, nil
}
