package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

	inMaintenance := r.windows(ctx).Active(config.Ref(spec.Site, spec.Key), out.CheckedAt)

	_, err = r.DB.Ent.Result.Create().
		SetEndpointID(endpointID).
		SetSlot(slot).
		SetRegion(region).
		SetCheckedAt(out.CheckedAt).
		SetSuccess(out.Success).
		SetResponseTimeMs(out.ResponseTime.Milliseconds()).
		SetError(truncate(out.Error, 1000)).
		SetConditions(out.Conditions).
		SetMaintenance(inMaintenance).
		OnConflict(entsql.ConflictColumns(result.FieldEndpointID, result.FieldSlot, result.FieldRegion)).
		DoNothing().
		ID(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("insert result: %w", err)
	}

	status, err := r.updateState(ctx, endpointID, spec, region, out, ep.ResumedAt, inMaintenance)
	if err != nil {
		return true, err
	}
	if err := events.Publish(ctx, r.DB.SQL, events.Update{
		Key:            config.Ref(spec.Site, spec.Key),
		Status:         status,
		Success:        out.Success,
		CheckedAt:      out.CheckedAt,
		ResponseTimeMs: out.ResponseTime.Milliseconds(),
	}); err != nil {
		log.Warn().Err(err).Str("endpoint", spec.Key).Msg("publish event")
	}
	return true, nil
}

// updateState applies out to the endpoint's state and queues the alerts it
// triggers or resolves, in one transaction. It locks the state row, which also
// covers the endpoint's region states, so concurrent results are applied one
// after the other. It returns the endpoint's new status, or statusMaintenance
// during maintenance.
//
// The first result after a resume starts from a fresh state. Counters and
// alerts from before the pause would otherwise fire on one failure, or send
// a resolve for an outage that ended long ago.
//
// A result during maintenance leaves the status, counters and alerts alone.
// A region's first result after it restarts its failure and success counts
// but keeps the status and triggered alerts. An alert that fired before the
// window still resolves after it, with its down-since, and one that's still
// failing doesn't fire again.
func (r *Recorder) updateState(ctx context.Context, endpointID int, spec *config.Endpoint, region string, out checker.Outcome, resumedAt *time.Time, inMaintenance bool) (string, error) {
	tx, err := r.DB.Ent.Tx(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	st, err := lockState(ctx, tx, endpointID)
	if err != nil {
		return "", err
	}
	regions, err := loadRegions(ctx, tx, endpointID, spec)
	if err != nil {
		return "", err
	}

	prev := state{Status: string(st.Status), Triggered: st.TriggeredAlerts, ChangedAt: st.ChangedAt}
	if resumed(st.LastCheckedAt, resumedAt) {
		prev = state{Status: string(endpointstate.StatusUnknown), ChangedAt: *resumedAt}
	}
	stored := regions[region]
	cur := regionState{Status: string(regionstate.StatusUnknown)}
	if stored != nil && !resumed(&stored.LastCheckedAt, resumedAt) {
		cur = toRegionState(stored)
	}
	others, awaited := otherRegions(spec, region, regions, st, out.CheckedAt, resumedAt)

	updated, evs := prev, []notify.Event(nil)
	if !inMaintenance {
		if stored != nil && stored.Maintenance {
			cur.Failures, cur.Successes = 0, 0
		}
		cur = nextRegion(cur, prev.Triggered, out, spec)
		updated, evs = next(prev, cur, others, out, spec)
	}

	upd := tx.EndpointState.UpdateOne(st).
		SetStatus(endpointstate.Status(updated.Status)).
		SetTriggeredAlerts(orEmpty(updated.Triggered)).
		SetAwaitedRegions(awaited)
	if updated.Status != string(st.Status) {
		upd.SetChangedAt(out.CheckedAt)
	}
	if st.LastCheckedAt == nil || !out.CheckedAt.Before(*st.LastCheckedAt) {
		upd.SetLastCheckedAt(out.CheckedAt).
			SetLastResponseTimeMs(out.ResponseTime.Milliseconds()).
			SetLastError(truncate(out.Error, 1000))
	}
	if err := upd.Exec(ctx); err != nil {
		return "", fmt.Errorf("update state: %w", err)
	}
	if err := saveRegion(ctx, tx, endpointID, region, stored, cur, out, inMaintenance); err != nil {
		return "", err
	}
	if err := notify.Enqueue(ctx, tx, endpointID, evs); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("update state: %w", err)
	}

	if inMaintenance {
		return statusMaintenance, nil
	}
	if updated.Status != prev.Status {
		log.Info().Str("endpoint", spec.Key).Str("from", prev.Status).Str("to", updated.Status).Msg("status changed")
	}
	if len(evs) > 0 {
		r.Notify.Wake()
	}
	return updated.Status, nil
}

// silentAfter is how long after its last result a region stops counting
// toward the quorum: two missed checks.
func silentAfter(spec *config.Endpoint) time.Duration {
	return 2*spec.Interval.D() + spec.Timeout.D() + LiveTimeout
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
			o.regionState = toRegionState(rs)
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

func toRegionState(rs *ent.RegionState) regionState {
	return regionState{
		Status:    string(rs.Status),
		Failures:  rs.ConsecutiveFailures,
		Successes: rs.ConsecutiveSuccesses,
		Failing:   rs.FailingAlerts,
	}
}

// orEmpty keeps an upsert or a JSON column from treating nil flags as unset.
func orEmpty(flags []bool) []bool {
	if flags == nil {
		return []bool{}
	}
	return flags
}

// saveRegion stores rs and out as region's state. stored is the row it
// replaces, whose last check is kept if it's newer than out.
func saveRegion(ctx context.Context, tx *ent.Tx, endpointID int, region string, stored *ent.RegionState, rs regionState, out checker.Outcome, inMaintenance bool) error {
	at, rt, msg := out.CheckedAt, out.ResponseTime.Milliseconds(), truncate(out.Error, 1000)
	if stored != nil && stored.LastCheckedAt.After(at) {
		at, rt, msg = stored.LastCheckedAt, stored.LastResponseTimeMs, stored.LastError
	}
	err := tx.RegionState.Create().
		SetEndpointID(endpointID).
		SetRegion(region).
		SetStatus(regionstate.Status(rs.Status)).
		SetConsecutiveFailures(rs.Failures).
		SetConsecutiveSuccesses(rs.Successes).
		SetFailingAlerts(orEmpty(rs.Failing)).
		SetLastCheckedAt(at).
		SetLastResponseTimeMs(rt).
		SetLastError(msg).
		SetMaintenance(inMaintenance).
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
// those of regions spec no longer has, so a region that's added back later
// doesn't continue from its old counts.
func loadRegions(ctx context.Context, tx *ent.Tx, endpointID int, spec *config.Endpoint) (map[string]*ent.RegionState, error) {
	_, err := tx.RegionState.Delete().
		Where(regionstate.EndpointID(endpointID), regionstate.RegionNotIn(spec.CheckRegions()...)).
		Exec(ctx)
	if err != nil {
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

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
