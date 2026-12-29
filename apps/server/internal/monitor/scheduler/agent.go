package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/netguard"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1/agentv1connect"
)

const (
	syncTimeout = 10 * time.Second
	// ReportTimeout is how long one attempt to report a result can take.
	ReportTimeout = 10 * time.Second
	// maxSkipped is how many skipped endpoints argus accepts from an agent.
	maxSkipped = 100
)

// Agent checks its share of a region's endpoints. The argus it connects to
// assigns them and stores the results, so an agent needs no database.
type Agent struct {
	ID      string
	Client  agentv1connect.AgentServiceClient
	Version string

	pool
	revision string
	// The assigned endpoints it can't check, up to maxSkipped.
	skipped  []*agentv1.SkippedEndpoint
	unsent   unsentResults
	lastSync atomic.Int64 // Unix milliseconds
}

func NewAgent(c agentv1connect.AgentServiceClient, version string) *Agent {
	return &Agent{ID: uuid.NewString(), Client: c, Version: version, pool: pool{running: map[string]*runner{}}, unsent: unsentResults{added: make(chan struct{}, 1)}}
}

// Synced reports whether the agent still holds its share of the endpoints.
func (a *Agent) Synced() bool {
	return time.Since(time.UnixMilli(a.lastSync.Load())) < LiveTimeout
}

// Run checks the agent's endpoints until ctx is done. While argus is
// unreachable it keeps checking them and reports the results afterwards. It
// returns an error when argus refuses the token.
func (a *Agent) Run(ctx context.Context) error {
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	stopping, stop := context.WithCancel(sctx)
	defer stop()
	var senders sync.WaitGroup
	for range reportsAtOnce {
		senders.Go(func() { a.sendResults(sctx, stopping) })
	}

	err := a.keepSynced(ctx)
	defer time.AfterFunc(stopTimeout, cancel).Stop()
	a.stopChecks()
	if err != nil {
		cancel() // argus refuses everything
	} else {
		_, err := a.Client.Leave(sctx, connect.NewRequest(&agentv1.LeaveRequest{AgentId: a.ID}))
		log.Info().Err(err).Msg("agent left its region")
	}
	a.waitForChecks(sctx)
	stop()
	senders.Wait()
	a.unsent.logStop()
	return err
}

// keepSynced syncs with argus until ctx is done, or argus refuses the token.
func (a *Agent) keepSynced(ctx context.Context) error {
	t := time.NewTicker(HeartbeatInterval)
	defer t.Stop()
	for {
		err := a.sync(ctx)
		if connect.CodeOf(err) == connect.CodeUnauthenticated {
			return err
		}
		if err != nil && ctx.Err() == nil {
			log.Error().Err(err).Msg("sync with argus")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (a *Agent) sync(ctx context.Context) error {
	host, _ := os.Hostname()
	sctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	res, err := a.Client.Sync(sctx, connect.NewRequest(&agentv1.SyncRequest{
		AgentId: a.ID, Hostname: host, Revision: a.revision, Version: a.Version, Skipped: a.skipped, SentAt: timestamppb.Now(),
	}))
	if err != nil {
		return err
	}
	if !res.Msg.Unchanged {
		tasks, skipped, err := a.tasks(res.Msg)
		if err != nil {
			return err
		}
		a.reconcile(ctx, tasks)
		a.revision, a.skipped = res.Msg.Revision, skipped
		log.Info().Str("region", res.Msg.Region).Str("argusVersion", res.Msg.Version).Int("endpoints", len(tasks)).Msg("endpoints assigned")
	}
	a.lastSync.Store(time.Now().UnixMilli())
	return nil
}

func (a *Agent) tasks(res *agentv1.SyncResponse) (map[string]task, []*agentv1.SkippedEndpoint, error) {
	guard, err := netguard.New(res.GetNetwork().GetAllowCidrs(), res.GetNetwork().GetDenyCidrs())
	if err != nil {
		return nil, nil, fmt.Errorf("network: %w", err)
	}
	network, err := proto.Marshal(res.GetNetwork())
	if err != nil {
		return nil, nil, err
	}
	var skipped []*agentv1.SkippedEndpoint
	tasks := make(map[string]task, len(res.Assignments))
	for _, as := range res.Assignments {
		spec, err := decodeSpec(as)
		if err != nil {
			log.Error().Err(err).Str("endpoint", config.Ref(as.Site, spec.Key)).Str("argusVersion", res.Version).Str("version", a.Version).
				Msg("can't check the endpoint as it's defined. Run the agent with the version of argus")
			if len(skipped) < maxSkipped {
				skipped = append(skipped, &agentv1.SkippedEndpoint{Site: as.Site, Key: spec.Key, Reason: db.Text(err.Error(), maxText)})
			}
			continue
		}
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(as)
		if err != nil {
			return nil, nil, err
		}
		e := assigned{Assignment: as, spec: spec}
		if as.Restricted {
			e.guard = guard
			b = append(b, network...)
		}
		tasks[config.Ref(spec.Site, spec.Key)] = task{
			hash: sha256.Sum256(b),
			run: func(ctx, stopping context.Context) {
				check := func(slot int64) { a.check(ctx, e, slot) }
				check(SlotAt(spec, time.Now()))
				scheduleOf(spec).run(stopping, check)
			},
		}
	}
	return tasks, skipped, nil
}

// decodeSpec fails on settings that this version doesn't have. Ignoring them
// could turn a failing check into a passing one.
func decodeSpec(as *agentv1.Assignment) (*config.Endpoint, error) {
	var spec config.Endpoint
	dec := json.NewDecoder(bytes.NewReader(as.Spec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return &spec, err
	}
	spec.Site = as.Site
	return &spec, errors.Join(spec.Validate("endpoint")...)
}

type assigned struct {
	*agentv1.Assignment
	spec  *config.Endpoint
	guard *netguard.Guard
}

func (a *Agent) check(ctx context.Context, e assigned, slot int64) {
	out := e.run(ctx)
	if ctx.Err() != nil {
		return // cut off, no longer the agent's, or changed mid-check
	}
	observe(e.spec, out)
	checksTotal.WithLabelValues(e.spec.Key, e.spec.Site, strconv.FormatBool(out.Success)).Inc()
	a.unsent.add(resultToProto(e.spec, slot, out))
}

// run returns an outcome that quotes secrets by reference.
func (e assigned) run(ctx context.Context) checker.Outcome {
	if e.SecretsError != "" {
		return checker.Outcome{CheckedAt: time.Now(), Error: e.SecretsError}
	}
	resolved := *e.spec
	fill, redact := secrets.FillEndpoint(&resolved, e.Secrets)
	out := checker.Run(ctx, &resolved, e.guard, fill, redact)
	out.Error = redact(out.Error)
	return out
}

func resultToProto(spec *config.Endpoint, slot int64, out checker.Outcome) *agentv1.ReportResultRequest {
	req := &agentv1.ReportResultRequest{
		Site:         spec.Site,
		Key:          spec.Key,
		Slot:         slot,
		CheckedAt:    timestamppb.New(out.CheckedAt),
		Success:      out.Success,
		Degraded:     out.Degraded,
		ResponseTime: durationpb.New(out.ResponseTime),
		Error:        db.Text(out.Error, maxText),
	}
	for _, c := range out.Conditions {
		req.Conditions = append(req.Conditions, &agentv1.ConditionResult{Condition: c.Condition, Success: c.Success})
	}
	for _, f := range out.Failed {
		req.FailedConditions = append(req.FailedConditions, db.Text(f, maxText))
	}
	return req
}
