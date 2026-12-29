// Package scheduler runs checks for the endpoints this worker owns.
package scheduler

import (
	"context"
	"crypto/sha256"
	"os"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/result"
	entworker "github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/netguard"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
)

const (
	HeartbeatInterval = 5 * time.Second
	// A worker missing heartbeats for this long is treated as dead and its
	// endpoints move to the others.
	LiveTimeout = 15 * time.Second
)

type Worker struct {
	ID       string
	DB       *db.DB
	Recorder *Recorder
	Secrets  *secrets.Store
	// Limits the addresses checks of endpoints from outside the config
	// files connect to. Nil without restricted network mode.
	Guard *netguard.Guard

	pool
	// Of the share that's running.
	revision [32]byte

	// crash skips deregistering on shutdown; tests use it to simulate a
	// worker dying.
	crash bool
}

func NewWorker(d *db.DB, rec *Recorder) *Worker {
	return &Worker{ID: uuid.NewString(), DB: d, Recorder: rec, pool: pool{running: map[string]*runner{}}}
}

// Run heartbeats and reconciles owned endpoints until ctx is done, then
// deregisters so the others take over right away instead of after LiveTimeout.
func (w *Worker) Run(ctx context.Context) error {
	log.Info().Str("worker", w.ID).Msg("worker started")

	t := time.NewTicker(HeartbeatInterval)
	defer t.Stop()
	for {
		if err := w.tick(ctx); err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("worker tick")
		}
		select {
		case <-ctx.Done():
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
			defer cancel()
			w.stopChecks()
			if !w.crash {
				_, err := w.DB.Ent.Worker.Delete().Where(entworker.ID(w.ID)).Exec(sctx)
				log.Info().Err(err).Msg("worker deregistered")
			}
			w.waitForChecks(sctx)
			return nil
		case <-t.C:
		}
	}
}

func (w *Worker) tick(ctx context.Context) error {
	host, _ := os.Hostname()
	share, err := Claim(ctx, w.DB, Member{ID: w.ID, Region: config.HomeRegion, Hostname: host})
	if err != nil {
		return err
	}
	liveWorkers.Set(float64(share.LiveWorkers))
	if share.Revision == w.revision {
		return nil
	}

	assignments, err := share.Load(ctx, w.DB)
	if err != nil {
		return err
	}
	tasks := make(map[string]task, len(assignments))
	for _, a := range assignments {
		tasks[config.Ref(a.Row.Site, a.Row.Key)] = task{
			hash: runHash(a.Row),
			run:  func(ctx, stopping context.Context) { w.runEndpoint(ctx, stopping, a) },
		}
	}
	w.reconcile(ctx, tasks)
	w.revision = share.Revision
	return nil
}

// runHash changes when the runner must restart: a new spec, or a resume that
// happened between two ticks, which leaves the spec as it was.
func runHash(e *ent.Endpoint) [32]byte {
	h := sha256.New()
	h.Write(e.Spec)
	// The source and origin decide whose secrets the spec's references
	// resolve in, and whether the guard applies.
	h.Write([]byte("\x00" + string(e.Source) + "\x00" + e.Origin))
	if e.ResumedAt != nil {
		h.Write([]byte(e.ResumedAt.UTC().Format(time.RFC3339Nano)))
	}
	return [32]byte(h.Sum(nil))
}

func (w *Worker) runEndpoint(ctx, stopping context.Context, a Assignment) {
	if a.Spec.Type == "push" {
		w.watchPush(ctx, stopping, a.Row.ID, &a.Spec, a.Row.ResumedAt)
		return
	}
	guard := w.Guard
	if a.FromConfigFiles() {
		guard = nil
	}
	check := func(slot int64) { w.check(ctx, a.Row.ID, &a.Spec, a.SecretScope(), guard, slot) }

	// Fill the current slot right away unless someone already did, so a new
	// owner (or a fresh endpoint with a long interval) doesn't wait a whole
	// interval.
	cur := SlotAt(&a.Spec, time.Now())
	exists, err := w.DB.Ent.Result.Query().
		Where(result.EndpointID(a.Row.ID), result.Slot(cur), result.Region(config.HomeRegion)).Exist(ctx)
	if err == nil && !exists {
		check(cur)
	}
	scheduleOf(&a.Spec).run(stopping, check)
}

func (w *Worker) check(ctx context.Context, endpointID int, spec *config.Endpoint, scope string, guard *netguard.Guard, slot int64) {
	out := w.run(ctx, spec, scope, guard)
	if ctx.Err() != nil {
		return // cut off, or lost ownership mid-check and the new owner covers this slot
	}
	stored, err := w.Recorder.Record(ctx, endpointID, spec, config.HomeRegion, slot, out)
	if err != nil {
		log.Error().Err(err).Str("endpoint", spec.Key).Msg("record result")
		return
	}
	if !stored {
		return
	}
	observe(spec, out)
	checksTotal.WithLabelValues(spec.Key, spec.Site, strconv.FormatBool(out.Success)).Inc()
}

// run checks spec with its secrets resolved. The outcome quotes them by
// reference, and the recorder gets spec as stored, so the values stay out
// of results and alerts.
func (w *Worker) run(ctx context.Context, spec *config.Endpoint, scope string, guard *netguard.Guard) checker.Outcome {
	resolved := *spec
	fill, redact, err := w.Secrets.ResolveEndpoint(ctx, scope, &resolved)
	if err != nil {
		return checker.Outcome{CheckedAt: time.Now(), Error: err.Error()}
	}
	out := checker.Run(ctx, &resolved, guard, fill, redact)
	out.Error = redact(out.Error)
	return out
}
