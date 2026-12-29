package admin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/checktemplate"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/predicate"
	"github.com/ArnoldVanN/argus/apps/server/ent/region"
	"github.com/ArnoldVanN/argus/apps/server/ent/regiontoken"
	"github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/scheduler"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
	"github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1/adminv1connect"
)

const maxTokenName = 80

type RegionService struct{ *Service }

var _ adminv1connect.RegionServiceHandler = RegionService{}

// unknownRegions returns an error for each region of e that doesn't exist.
func (s *Service) unknownRegions(ctx context.Context, where string, e *config.Endpoint) ([]error, error) {
	if len(e.Regions) == 0 {
		return nil, nil
	}
	keys, err := s.Regions.Keys(ctx)
	if err != nil {
		return nil, err
	}
	return e.UnknownRegions(where, keys), nil
}

// saveEndpoint runs save in a transaction that keeps the regions and alert
// targets of e from being deleted.
func (s *Service) saveEndpoint(ctx context.Context, e *config.Endpoint, save func(*ent.Tx) error) error {
	return s.tx(ctx, func(tx *ent.Tx) error {
		if err := s.Regions.Lock(ctx, tx, e.CheckRegions()); errors.Is(err, regions.ErrNotFound) {
			return invalid([]error{err})
		} else if err != nil {
			return err
		}
		var targets []string
		for _, a := range e.Alerts {
			targets = append(targets, a.Target)
		}
		if err := lockTargets(ctx, tx, targets); err != nil {
			return err
		}
		return save(tx)
	})
}

func (s RegionService) ListRegions(ctx context.Context, _ *connect.Request[adminv1.ListRegionsRequest]) (*connect.Response[adminv1.ListRegionsResponse], error) {
	all, err := s.Regions.All(ctx)
	if err != nil {
		return nil, err
	}
	tokens, err := s.DB.Ent.RegionToken.Query().Order(ent.Asc(regiontoken.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	agents, err := s.DB.Ent.Worker.Query().
		Where(worker.RegionNEQ(config.HomeRegion), worker.LastHeartbeatGT(time.Now().Add(-scheduler.LiveTimeout))).
		Order(ent.Asc(worker.FieldStartedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}
	resp := &adminv1.ListRegionsResponse{}
	for _, def := range all {
		r := &adminv1.Region{Key: def.Key, Source: adminv1.Source_SOURCE_API, ConfigToken: def.Token != "", AlertTargets: def.AlertTargets}
		if s.Regions.Declared(def.Key) != nil {
			r.Source = adminv1.Source_SOURCE_CONFIG
		}
		for _, t := range tokens {
			if t.Region == def.Key {
				r.Tokens = append(r.Tokens, regionTokenToProto(t))
			}
		}
		for _, a := range agents {
			if a.Region == def.Key {
				r.Agents = append(r.Agents, agentToProto(a))
			}
		}
		resp.Regions = append(resp.Regions, r)
	}
	return connect.NewResponse(resp), nil
}

func regionTokenToProto(t *ent.RegionToken) *adminv1.RegionToken {
	out := &adminv1.RegionToken{Id: int64(t.ID), Name: t.Name, Prefix: t.Prefix, CreatedAt: timestamppb.New(t.CreatedAt)}
	if t.LastUsedAt != nil {
		out.LastUsedAt = timestamppb.New(*t.LastUsedAt)
	}
	return out
}

func agentToProto(w *ent.Worker) *adminv1.RegionAgent {
	out := &adminv1.RegionAgent{Hostname: w.Hostname, Version: w.Version, StartedAt: timestamppb.New(w.StartedAt)}
	for _, e := range w.Skipped {
		out.Unchecked = append(out.Unchecked, &adminv1.UncheckedEndpoint{Endpoint: e.Endpoint, Reason: e.Reason})
	}
	return out
}

func (s RegionService) PutRegion(ctx context.Context, req *connect.Request[adminv1.PutRegionRequest]) (*connect.Response[adminv1.PutRegionResponse], error) {
	key := req.Msg.Key
	switch {
	case key == config.HomeRegion:
		return nil, invalid([]error{fmt.Errorf("key: %q is the region of the argus workers", key)})
	case !config.ValidKey(key):
		return nil, invalid([]error{fmt.Errorf("key: %q must be lowercase letters, digits, - and _", key)})
	case s.Regions.Declared(key) != nil:
		return nil, configOwned("region", key)
	}
	var errs []error
	for _, target := range req.Msg.AlertTargets {
		ok := config.ValidKey(target)
		if ok {
			var err error
			if ok, err = s.exists(ctx, config.KindAlertTarget, target); err != nil {
				return nil, err
			}
		}
		if !ok {
			errs = append(errs, fmt.Errorf("alert_targets: %w", config.UnknownRegionTarget(target)))
		}
	}
	if len(errs) > 0 {
		return nil, invalid(errs)
	}
	err := s.tx(ctx, func(tx *ent.Tx) error {
		if err := lockTargets(ctx, tx, req.Msg.AlertTargets); err != nil {
			return err
		}
		create := tx.Region.Create().SetKey(key).SetAlertTargets(req.Msg.AlertTargets)
		var err error
		if req.Msg.CreateOnly {
			err = created(create.Exec(ctx), "a region", key)
		} else if err = create.OnConflictColumns(region.FieldKey).DoNothing().Exec(ctx); errors.Is(err, sql.ErrNoRows) {
			return tx.Region.Update().Where(region.Key(key)).SetAlertTargets(req.Msg.AlertTargets).Exec(ctx)
		}
		if err != nil {
			return err
		}
		// Tokens remain when a region is removed from the config file. Without
		// this, they would be valid again.
		_, err = tx.RegionToken.Delete().Where(regiontoken.Region(key)).Exec(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&adminv1.PutRegionResponse{}), nil
}

func (s RegionService) DeleteRegion(ctx context.Context, req *connect.Request[adminv1.DeleteRegionRequest]) (*connect.Response[adminv1.DeleteRegionResponse], error) {
	key := req.Msg.Key
	if s.Regions.Declared(key) != nil {
		return nil, configOwned("region", key)
	}
	err := s.tx(ctx, func(tx *ent.Tx) error {
		// Before looking for uses, since it waits for the saves and pulls that are
		// adding one.
		if err := regions.Delete(ctx, tx, key); err != nil {
			return err
		}
		uses, err := checkUses(ctx, tx.Client(), func(e config.Endpoint) bool { return slices.Contains(e.Regions, key) })
		if err != nil {
			return err
		}
		// Config sync applies a pulled file later, so its endpoints may not be
		// stored yet.
		pulled, err := s.GitOps.RegionEndpoints(ctx, key)
		if err != nil {
			return err
		}
		for _, ref := range pulled {
			if use := "endpoint " + ref; !slices.Contains(uses, use) {
				uses = append(uses, use)
			}
		}
		return checkUnused("region", key, uses)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&adminv1.DeleteRegionResponse{}), nil
}

// checkUnused refuses to delete an item that has uses.
func checkUnused(kind, key string, uses []string) error {
	if len(uses) == 0 {
		return nil
	}
	return connect.NewError(connect.CodeFailedPrecondition,
		fmt.Errorf("%s is used by %s. Remove the %s from their settings first", key, summarize(uses), kind))
}

// checkUses names the enabled endpoints that match where, and the check
// templates, with settings that match.
func checkUses(ctx context.Context, c *ent.Client, match func(config.Endpoint) bool, where ...predicate.Endpoint) ([]string, error) {
	var uses []string
	eps, err := c.Endpoint.Query().
		Where(endpoint.Enabled(true)).Where(where...).
		Order(endpoint.BySite(), endpoint.ByKey()).
		All(ctx)
	if err != nil {
		return nil, err
	}
	for _, e := range eps {
		var spec config.Endpoint
		if err := json.Unmarshal(e.Spec, &spec); err != nil {
			return nil, fmt.Errorf("endpoint %s: %w", config.Ref(e.Site, e.Key), err)
		}
		if match(spec) {
			uses = append(uses, "endpoint "+config.Ref(e.Site, e.Key))
		}
	}
	templates, err := c.CheckTemplate.Query().Order(checktemplate.ByKey()).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range templates {
		var spec config.Endpoint
		if err := json.Unmarshal(t.Spec, &spec); err != nil {
			return nil, fmt.Errorf("check template %s: %w", t.Key, err)
		}
		if match(spec) {
			uses = append(uses, "check template "+t.Key)
		}
	}
	return uses, nil
}

// summarize lists the first items and counts the rest.
func summarize(items []string) string {
	const shown = 10
	if len(items) <= shown {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(items[:shown], ", "), len(items)-shown)
}

func (s RegionService) CreateRegionToken(ctx context.Context, req *connect.Request[adminv1.CreateRegionTokenRequest]) (*connect.Response[adminv1.CreateRegionTokenResponse], error) {
	name := strings.TrimSpace(req.Msg.Name)
	if n := utf8.RuneCountInString(name); n == 0 || n > maxTokenName {
		return nil, invalid([]error{fmt.Errorf("name: must have 1 to %d characters", maxTokenName)})
	}
	token, row, err := s.Regions.Issue(ctx, req.Msg.Region, name)
	if errors.Is(err, regions.ErrNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no region with key %q", req.Msg.Region))
	}
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&adminv1.CreateRegionTokenResponse{Token: regionTokenToProto(row), Secret: token}), nil
}

func (s RegionService) DeleteRegionToken(ctx context.Context, req *connect.Request[adminv1.DeleteRegionTokenRequest]) (*connect.Response[adminv1.DeleteRegionTokenResponse], error) {
	if _, err := s.DB.Ent.RegionToken.Delete().Where(regiontoken.ID(int(req.Msg.Id))).Exec(ctx); err != nil {
		return nil, err
	}
	return connect.NewResponse(&adminv1.DeleteRegionTokenResponse{}), nil
}
