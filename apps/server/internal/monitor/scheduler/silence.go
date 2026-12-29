package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpointstate"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/events"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
)

const silenceInterval = 30 * time.Second

// WatchSilence sets endpoints that no region reports on to unknown and alerts
// about regions whose agents don't check everything, until ctx is done. While at least one region
// reports on an endpoint, its results leave the silent ones out of the status.
func WatchSilence(ctx context.Context, d *db.DB, r *regions.Store) {
	now := time.Now()
	w := silenceWatch{db: d, regions: r, started: now, lastRun: now}
	t := time.NewTicker(silenceInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			w.run(ctx, now)
		}
	}
}

type silenceWatch struct {
	db      *db.DB
	regions *regions.Store
	// Since when results and agents could reach the database without
	// interruption. Nothing counts as silent for longer.
	started time.Time
	// When run last succeeded for the regions.
	lastRun time.Time
	// The endpoints that were overdue at the last tick.
	overdue map[int]bool
	// Since when a region's agents have differed from whether it's degraded.
	changing map[string]time.Time
}

func (w *silenceWatch) run(ctx context.Context, now time.Time) {
	if now.Sub(w.lastRun) > 2*silenceInterval {
		w.started = now
	}
	if err := w.tick(ctx, now); err != nil && ctx.Err() == nil {
		log.Error().Err(err).Msg("mark silent endpoints")
	}
	if err := w.checkRegions(ctx, now); err == nil {
		w.lastRun = now
	} else if ctx.Err() == nil {
		log.Error().Err(err).Msg("check the regions' agents")
	}
}

func (w *silenceWatch) tick(ctx context.Context, now time.Time) error {
	rows, err := w.db.SQL.QueryContext(ctx, `
SELECT e.id FROM endpoints e JOIN endpoint_states s ON s.endpoint_id = e.id
WHERE e.enabled AND NOT e.paused AND s.status <> 'unknown'
  AND s.last_checked_at < $1::timestamptz - 2 * e.interval_seconds * interval '1 second'`, now)
	if err != nil {
		return fmt.Errorf("find overdue endpoints: %w", err)
	}
	defer rows.Close()
	overdue := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return err
		}
		overdue[id] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	overdueBefore := w.overdue
	w.overdue = overdue
	var errs []error
	for _, id := range slices.Sorted(maps.Keys(overdue)) {
		// One whose interval was just shortened is overdue until its next check.
		if !overdueBefore[id] {
			continue
		}
		if err := w.markIfSilent(ctx, id, now); err != nil {
			errs = append(errs, fmt.Errorf("endpoint %d: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

func (w *silenceWatch) markIfSilent(ctx context.Context, id int, now time.Time) error {
	tx, err := w.db.Ent.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if exists, err := lockEndpoint(ctx, tx, id); err != nil || !exists {
		return err
	}
	st, err := lockState(ctx, tx, id)
	if err != nil {
		return err
	}
	e, err := tx.Endpoint.Query().Where(endpoint.ID(id), endpoint.Enabled(true), endpoint.Paused(false)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var spec config.Endpoint
	if err := json.Unmarshal(e.Spec, &spec); err != nil {
		return fmt.Errorf("endpoint spec: %w", err)
	}
	spec.Site = e.Site

	if st.LastCheckedAt == nil || st.Status == endpointstate.StatusUnknown {
		return nil
	}
	quietSince := *st.LastCheckedAt
	if w.started.After(quietSince) {
		quietSince = w.started
	}
	if e.ResumedAt != nil && e.ResumedAt.After(quietSince) {
		quietSince = *e.ResumedAt
	}
	if now.Sub(quietSince) < silentAfter(&spec) {
		return nil
	}

	if err := tx.EndpointState.UpdateOne(st).SetStatus(endpointstate.StatusUnknown).Exec(ctx); err != nil {
		return err
	}
	ref := config.Ref(spec.Site, spec.Key)
	// The current slot has no results, so its counts are zero.
	if err := events.Publish(ctx, tx, events.Update{
		Key: ref, Status: string(endpointstate.StatusUnknown), Slot: SlotAt(&spec, now),
		CheckedAt: *st.LastCheckedAt, ResponseTimeMs: st.LastResponseTimeMs,
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	log.Warn().Str("endpoint", ref).Strs("regions", spec.CheckRegions()).Time("lastCheckedAt", *st.LastCheckedAt).
		Msg("no region reports on an endpoint, so its status is unknown now")
	return nil
}
