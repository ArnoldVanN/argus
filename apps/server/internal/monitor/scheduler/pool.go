package scheduler

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/cluster"
)

// pool runs a task for each endpoint this process checks.
type pool struct {
	mu      sync.Mutex
	running map[string]*runner
}

type task struct {
	// A running task is replaced when its hash changes.
	hash [32]byte
	// run starts checks until stopping is done. The running one is cut off when
	// ctx is done.
	run func(ctx, stopping context.Context)
}

type runner struct {
	// Lets the running check finish.
	stop context.CancelFunc
	// Cuts off the running check.
	cancel context.CancelFunc
	done   chan struct{}
	hash   [32]byte
}

// stopTimeout is how long a stopping worker or agent takes at most, less than
// the 10 seconds after which Docker kills its container.
const stopTimeout = 5 * time.Second

// reconcile makes tasks, by endpoint ref, the ones that run. They outlive ctx
// until stopChecks.
func (p *pool) reconcile(ctx context.Context, tasks map[string]task) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for ref, r := range p.running {
		t, ok := tasks[ref]
		if ok && t.hash == r.hash {
			continue
		}
		r.cancel()
		<-r.done
		delete(p.running, ref)
		if !ok {
			site, key := config.ParseRef(ref)
			forgetMetrics(key, site)
			log.Debug().Str("endpoint", ref).Msg("released endpoint")
		}
	}
	for ref, t := range tasks {
		if _, ok := p.running[ref]; ok {
			continue
		}
		tctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		stopping, stop := context.WithCancel(tctx)
		r := &runner{stop: stop, cancel: cancel, done: make(chan struct{}), hash: t.hash}
		p.running[ref] = r
		go func() {
			defer close(r.done)
			t.run(tctx, stopping)
		}()
		log.Debug().Str("endpoint", ref).Msg("acquired endpoint")
	}
	ownedEndpoints.Set(float64(len(p.running)))
}

// stopChecks starts no more checks. The running ones continue.
func (p *pool) stopChecks() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, r := range p.running {
		r.stop()
	}
}

// waitForChecks returns once the running checks finish, or cuts them off when
// ctx is done.
func (p *pool) waitForChecks(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for ref, r := range p.running {
		select {
		case <-r.done:
		case <-ctx.Done():
		}
		r.cancel()
		<-r.done
		delete(p.running, ref)
	}
}

// schedule numbers the slots of an endpoint, the windows of one interval that
// each get one check. They're aligned to wall-clock time plus an offset per
// endpoint, so every worker in every region checks at the same moments.
type schedule struct{ intervalMs, offsetMs int64 }

func scheduleOf(spec *config.Endpoint) schedule {
	interval := spec.Interval.D().Milliseconds()
	return schedule{interval, cluster.Offset(config.Ref(spec.Site, spec.Key), interval)}
}

// SlotAt returns the slot of spec's endpoint that t is in.
func SlotAt(spec *config.Endpoint, t time.Time) int64 { return scheduleOf(spec).slot(t) }

func (s schedule) slot(t time.Time) int64 { return (t.UnixMilli() - s.offsetMs) / s.intervalMs }

func (s schedule) start(slot int64) time.Time {
	return time.UnixMilli(slot*s.intervalMs + s.offsetMs)
}

// run calls check at the start of each slot until ctx is done. Slots that
// start during a check are skipped.
func (s schedule) run(ctx context.Context, check func(slot int64)) {
	for {
		next := s.slot(time.Now()) + 1
		timer := time.NewTimer(time.Until(s.start(next)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		check(next)
	}
}
