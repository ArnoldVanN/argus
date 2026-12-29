// Package agent serves `argus agent`, which checks endpoints from another
// region: it assigns each agent its endpoints and stores the results.
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	"github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/api/auth"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/checker"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/scheduler"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	agentv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/agent/v1/agentv1connect"
)

// maxClockSkew is how far an agent's clock may be off. Regions are compared by
// the times of their results, so a wrong clock would make one look silent.
const maxClockSkew = 10 * time.Second

type Service struct {
	DB       *db.DB
	Recorder *scheduler.Recorder
	Secrets  *secrets.Store
	Network  config.Network
	// The version of argus.
	Version string
}

var _ agentv1connect.AgentServiceHandler = (*Service)(nil)

// workerID keeps an agent from using the row of a worker in another region.
func workerID(region, agentID string) string { return region + "/" + agentID }

func (s *Service) Sync(ctx context.Context, req *connect.Request[agentv1.SyncRequest]) (*connect.Response[agentv1.SyncResponse], error) {
	m, region := req.Msg, auth.Region(ctx)
	// Refused before it claims a share, whose results would be refused too.
	if age := time.Since(m.SentAt.AsTime()); age.Abs() > maxClockSkew {
		return nil, wrongClock(m.SentAt.AsTime())
	}
	member := scheduler.Member{ID: workerID(region, m.AgentId), Region: region, Hostname: m.Hostname, Version: m.Version}
	for _, e := range m.Skipped {
		member.Skipped = append(member.Skipped, schema.SkippedEndpoint{Endpoint: config.Ref(e.Site, e.Key), Reason: e.Reason})
	}
	share, err := scheduler.Claim(ctx, s.DB, member)
	if err != nil {
		return nil, err
	}
	revision, err := s.revision(ctx, share)
	if err != nil {
		return nil, err
	}
	res := &agentv1.SyncResponse{Region: region, Revision: revision, Version: s.Version}
	if revision == m.Revision {
		res.Unchanged = true
		return connect.NewResponse(res), nil
	}
	if m.Version != s.Version {
		log.Warn().Str("region", region).Str("host", m.Hostname).Str("agentVersion", m.Version).Str("version", s.Version).
			Msg("an agent runs another version than argus. It keeps checking, except for endpoints with settings its version doesn't have")
	}
	if s.Network.Restricted {
		res.Network = &agentv1.Network{AllowCidrs: s.Network.AllowCIDRs, DenyCidrs: s.Network.DenyCIDRs}
	}
	if res.Assignments, err = s.assignments(ctx, share); err != nil {
		return nil, err
	}
	return connect.NewResponse(res), nil
}

// revision changes with everything a SyncResponse for share depends on.
func (s *Service) revision(ctx context.Context, share scheduler.Share) (string, error) {
	stored, err := s.Secrets.Revision(ctx, share.SecretScopes())
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(fmt.Appendf(nil, "%x %s %q %+v", share.Revision, stored, s.Version, s.Network))
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Service) assignments(ctx context.Context, share scheduler.Share) ([]*agentv1.Assignment, error) {
	stored, err := s.Secrets.Load(ctx, share.SecretScopes())
	if err != nil {
		return nil, err
	}
	endpoints, err := share.Load(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out := make([]*agentv1.Assignment, 0, len(endpoints))
	for _, e := range endpoints {
		// Agents refuse settings they don't know. Omitting what a check doesn't
		// use keeps an older agent checking endpoints with new alert settings.
		// The stored JSON can also have settings that argus has removed since.
		sent := e.Spec
		sent.Name, sent.Description, sent.Links, sent.Alerts = "", "", nil, nil
		spec, err := json.Marshal(sent)
		if err != nil {
			return nil, err
		}
		a := &agentv1.Assignment{
			Site:       e.Row.Site,
			Spec:       spec,
			Restricted: s.Network.Restricted && !e.FromConfigFiles(),
		}
		if values, err := stored.EndpointValues(e.SecretScope(), &e.Spec); err != nil {
			a.SecretsError = err.Error()
		} else {
			a.Secrets = values
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Service) ReportResult(ctx context.Context, req *connect.Request[agentv1.ReportResultRequest]) (*connect.Response[agentv1.ReportResultResponse], error) {
	m, region := req.Msg, auth.Region(ctx)
	if skew := time.Since(m.SentAt.AsTime()); skew.Abs() > maxClockSkew {
		return nil, wrongClock(m.SentAt.AsTime())
	}
	e, err := s.DB.Ent.Endpoint.Query().
		Where(endpoint.Site(m.Site), endpoint.Key(m.Key), endpoint.Enabled(true)).
		Only(ctx)
	if ent.IsNotFound(err) {
		return connect.NewResponse(&agentv1.ReportResultResponse{}), nil
	}
	if err != nil {
		return nil, err
	}
	var spec config.Endpoint
	if err := json.Unmarshal(e.Spec, &spec); err != nil {
		return nil, fmt.Errorf("endpoint spec: %w", err)
	}
	spec.Site = e.Site

	checkedAt := m.CheckedAt.AsTime()
	age := time.Since(checkedAt)
	if age < -maxClockSkew || age > scheduler.MaxResultAge+maxClockSkew {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("checked_at %s must be in the last %s", checkedAt.Format(time.RFC3339), scheduler.MaxResultAge))
	}
	responseTime := m.ResponseTime.AsDuration()
	if responseTime > age+maxClockSkew {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("response_time %s is longer than the time since checked_at", responseTime))
	}
	if !slices.Contains(spec.CheckRegions(), region) || !checkedAs(&spec, m, checkedAt) {
		return connect.NewResponse(&agentv1.ReportResultResponse{}), nil
	}

	out := checker.Outcome{
		CheckedAt:    checkedAt,
		Success:      m.Success,
		Degraded:     m.Degraded,
		ResponseTime: responseTime,
		Error:        m.Error,
		Failed:       m.FailedConditions,
	}
	for _, c := range m.Conditions {
		out.Conditions = append(out.Conditions, schema.ConditionResult{Condition: c.Condition, Success: c.Success})
	}
	record := s.Recorder.Record
	delayed := age > spec.Timeout.D()+scheduler.ReportTimeout+maxClockSkew
	nextCheckDue := scheduler.SlotAt(&spec, time.Now()) > m.Slot
	if delayed && nextCheckDue {
		record = s.Recorder.RecordLate
	}
	stored, err := record(ctx, e.ID, &spec, region, m.Slot, out)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&agentv1.ReportResultResponse{Stored: stored}), nil
}

// wrongClock returns an error that agents retry on, unlike CodeInvalidArgument.
func wrongClock(sentAt time.Time) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("sent_at %s is too far from argus's time, %s. Synchronize the clocks", sentAt.Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)))
}

// checkedAs reports whether m is the result of a check by spec, and not by an
// older definition of the endpoint.
func checkedAs(spec *config.Endpoint, m *agentv1.ReportResultRequest, checkedAt time.Time) bool {
	// A clock adjustment can put a check just before its slot.
	off := m.Slot - scheduler.SlotAt(spec, checkedAt)
	sameSchedule := off >= -1 && off <= 1
	sameConditions := slices.EqualFunc(m.Conditions, spec.Conditions, func(r *agentv1.ConditionResult, c string) bool {
		return r.Condition == c
	})
	couldRun := len(m.Conditions) > 0
	return sameSchedule && (sameConditions || !couldRun)
}

func (s *Service) Leave(ctx context.Context, req *connect.Request[agentv1.LeaveRequest]) (*connect.Response[agentv1.LeaveResponse], error) {
	id := workerID(auth.Region(ctx), req.Msg.AgentId)
	if _, err := s.DB.Ent.Worker.Delete().Where(worker.ID(id)).Exec(ctx); err != nil {
		return nil, err
	}
	return connect.NewResponse(&agentv1.LeaveResponse{}), nil
}
