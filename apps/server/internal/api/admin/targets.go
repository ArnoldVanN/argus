package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"

	"connectrpc.com/connect"
	"entgo.io/ent/dialect/sql"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/alerttarget"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/predicate"
	"github.com/ArnoldVanN/argus/apps/server/internal/audit"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/gitops"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	adminv1 "github.com/ArnoldVanN/argus/packages/protos/gen/go/argus/admin/v1"
)

func (s *Service) PutAlertTarget(ctx context.Context, req *connect.Request[adminv1.PutAlertTargetRequest]) (*connect.Response[adminv1.PutAlertTargetResponse], error) {
	in := req.Msg.GetTarget()
	if in == nil {
		return nil, invalid([]error{errors.New("target is required")})
	}
	t := targetFromProto(in)
	var errs []error
	if t.Site != "" && !config.ValidKey(t.Site) {
		errs = append(errs, fmt.Errorf("site: invalid key %q", t.Site))
	}
	if req.Msg.Propose {
		if len(errs) > 0 {
			return nil, invalid(errs)
		}
		return s.proposeTarget(ctx, t, req.Msg.CreateOnly)
	}
	stored, storedSite, err := s.storedTarget(ctx, t.Site, t.Key)
	if err != nil {
		return nil, err
	}
	check, writes, serrs := s.targetSecrets(ctx, &t, stored, storedSite, t.Site, false)
	errs = append(errs, serrs...)
	errs = append(errs, check.Validate("target", s.SMTP)...)
	if len(errs) > 0 {
		return nil, invalid(errs)
	}
	if err := s.checkReserved(ctx, config.KindAlertTarget, t.Site, t.Key); err != nil {
		return nil, err
	}
	undo, err := s.writeSecrets(ctx, writes)
	if err != nil {
		return nil, err
	}
	spec, err := json.Marshal(t)
	if err != nil {
		undo()
		return nil, err
	}
	create := s.DB.Ent.AlertTarget.Create().
		SetKey(t.Key).
		SetSpec(spec).
		SetSite(t.Site).
		SetSource(alerttarget.SourceAPI)
	ref := config.Ref(t.Site, t.Key)
	if req.Msg.CreateOnly {
		err = created(create.Exec(ctx), "an alert target", ref)
	} else {
		err = guarded(create.OnConflict(sql.ConflictColumns(alerttarget.FieldSite, alerttarget.FieldKey), sql.ResolveWithNewValues(), onlyAPI(alerttarget.FieldSource)).Exec(ctx), "alert target", ref)
	}
	if err != nil {
		undo()
		return nil, err
	}
	return connect.NewResponse(&adminv1.PutAlertTargetResponse{Target: targetToProto(withoutSecrets(t))}), nil
}

func (s *Service) DeleteAlertTarget(ctx context.Context, req *connect.Request[adminv1.DeleteAlertTargetRequest]) (*connect.Response[adminv1.DeleteAlertTargetResponse], error) {
	on, key := req.Msg.Site, req.Msg.Key
	ref := config.Ref(on, key)
	if req.Msg.Propose && req.Msg.RemoveFromEndpoints {
		return nil, invalid([]error{errors.New("remove_from_endpoints can't be used with propose")})
	}
	if req.Msg.Propose {
		// The repository's file is validated without what the admin API created.
		uses, err := s.targetUses(ctx, s.DB.Ent, ref, endpoint.SourceEQ(endpoint.SourceAPI))
		if err != nil {
			return nil, err
		}
		if err := checkUnused("alert target", ref, uses); err != nil {
			return nil, err
		}
		if pr, ok, err := s.proposeDelete(ctx, config.KindAlertTarget, ref); err != nil || ok {
			return connect.NewResponse(&adminv1.DeleteAlertTargetResponse{ProposedIn: pr}), err
		}
	}
	err := s.tx(ctx, func(tx *ent.Tx) error {
		// Before looking for uses, since it waits for the saves that are adding one.
		n, err := tx.AlertTarget.Delete().
			Where(alerttarget.Site(on), alerttarget.Key(key), alerttarget.SourceEQ(alerttarget.SourceAPI)).
			Exec(ctx)
		if err != nil {
			return err
		}
		if n == 0 {
			return s.checkNotConfig(ctx, s.DB.Ent.AlertTarget.Query().Where(alerttarget.Site(on), alerttarget.Key(key)).Exist, "alert target", ref)
		}
		if req.Msg.RemoveFromEndpoints {
			if err := removeFromEndpoints(ctx, tx, on, ref); err != nil {
				return err
			}
		}
		uses, err := s.targetUses(ctx, tx.Client(), ref)
		if err != nil {
			return err
		}
		return checkUnused("alert target", ref, uses)
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&adminv1.DeleteAlertTargetResponse{}), nil
}

// removeFromEndpoints removes the alerts to site on's target ref from the admin
// API's endpoints, and records each changed endpoint in the audit log.
func removeFromEndpoints(ctx context.Context, tx *ent.Tx, on, ref string) error {
	q := tx.Endpoint.Query().Where(endpoint.SourceEQ(endpoint.SourceAPI)).Order(endpoint.ByID())
	if on != "" {
		q.Where(endpoint.Site(on))
	}
	// Saves of these endpoints wait. Results can still be stored, since their
	// foreign key only conflicts with FOR UPDATE.
	q.Modify(func(sel *sql.Selector) { sel.For("NO KEY UPDATE") })
	rows, err := q.All(ctx)
	if err != nil {
		return err
	}
	var entries []audit.Entry
	for _, r := range rows {
		var e config.Endpoint
		if err := json.Unmarshal(r.Spec, &e); err != nil {
			return fmt.Errorf("endpoint %s: %w", config.Ref(r.Site, r.Key), err)
		}
		n := len(e.Alerts)
		e.Alerts = slices.DeleteFunc(e.Alerts, func(a config.Alert) bool { return a.Target == ref })
		if len(e.Alerts) == n {
			continue
		}
		spec, err := json.Marshal(e)
		if err != nil {
			return err
		}
		before, err := audit.Snapshot(ctx, tx.Client(), audit.KindEndpoint, r.Site, r.Key)
		if err != nil {
			return err
		}
		if err := tx.Endpoint.UpdateOne(r).SetSpec(spec).Exec(ctx); err != nil {
			return err
		}
		after, err := audit.Snapshot(ctx, tx.Client(), audit.KindEndpoint, r.Site, r.Key)
		if err != nil {
			return err
		}
		if actor, ok := audit.ActorFrom(ctx); ok {
			if entry, changed := audit.Change(actor, audit.KindEndpoint, r.Key, before, after); changed {
				entries = append(entries, entry)
			}
		}
	}
	return audit.Record(ctx, tx.Client(), entries...)
}

// targetUses names the endpoints that match, the check templates and the
// regions that send alerts to the target.
func (s *Service) targetUses(ctx context.Context, c *ent.Client, ref string, endpoints ...predicate.Endpoint) ([]string, error) {
	uses, err := checkUses(ctx, c, func(e config.Endpoint) bool {
		return slices.ContainsFunc(e.Alerts, func(a config.Alert) bool { return a.Target == ref })
	}, endpoints...)
	if err != nil {
		return nil, err
	}
	all, err := s.Regions.All(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if slices.Contains(r.AlertTargets, ref) {
			uses = append(uses, "region "+r.Key)
		}
	}
	return uses, nil
}

// lockTargets keeps the alert targets from being deleted until tx ends.
func lockTargets(ctx context.Context, tx *ent.Tx, refs []string) error {
	for _, ref := range refs {
		on, key := config.ParseRef(ref)
		q := tx.AlertTarget.Query().Where(alerttarget.Site(on), alerttarget.Key(key))
		q.Modify(func(sel *sql.Selector) { sel.ForShare() })
		if _, err := q.Only(ctx); ent.IsNotFound(err) {
			return invalid([]error{fmt.Errorf("unknown alert target %q", ref)})
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ListAlertTargets(ctx context.Context, _ *connect.Request[adminv1.ListAlertTargetsRequest]) (*connect.Response[adminv1.ListAlertTargetsResponse], error) {
	rows, err := s.DB.Ent.AlertTarget.Query().Order(ent.Asc(alerttarget.FieldKey)).All(ctx)
	if err != nil {
		return nil, err
	}
	repoOf, err := s.repoNames(ctx)
	if err != nil {
		return nil, err
	}
	resp := &adminv1.ListAlertTargetsResponse{}
	for _, r := range rows {
		t, err := decodeTarget(r)
		if err != nil {
			return nil, err
		}
		resp.Targets = append(resp.Targets, &adminv1.Item{Key: r.Key, Source: source(string(r.Source)),
			Repo: repoOf(r.Origin), Site: r.Site, Type: t.Type})
	}
	return connect.NewResponse(resp), nil
}

func (s *Service) GetAlertTarget(ctx context.Context, req *connect.Request[adminv1.GetAlertTargetRequest]) (*connect.Response[adminv1.GetAlertTargetResponse], error) {
	ref := config.Ref(req.Msg.Site, req.Msg.Key)
	r, err := s.DB.Ent.AlertTarget.Query().Where(alerttarget.Site(req.Msg.Site), alerttarget.Key(req.Msg.Key)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	var origin string
	if r != nil {
		origin = r.Origin
	}
	has := func(d *gitops.Doc) bool { return d.AlertTarget(ref) != nil }
	if repo, pr, doc := s.pending(ctx, r != nil, origin, has); doc != nil {
		if def := doc.AlertTarget(ref); def != nil {
			resp := &adminv1.GetAlertTargetResponse{
				Target: targetToProto(withoutSecrets(*def)), Source: source("config"), Repo: repo.Config().Repo, ProposedIn: pr,
			}
			resp.UrlHost = s.urlHost(ctx, repo.Site(), def.URL)
			return connect.NewResponse(resp), nil
		}
	}
	if r == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no alert target %q", ref))
	}
	t, err := decodeTarget(r)
	if err != nil {
		return nil, err
	}
	resp := &adminv1.GetAlertTargetResponse{Target: targetToProto(withoutSecrets(t)), Source: source(string(r.Source)), Repo: s.repoOf(ctx, r.Origin)}
	resp.UrlHost = s.urlHost(ctx, secrets.Scope(r.Source == alerttarget.SourceAPI, r.Origin, r.Site), t.URL)
	return connect.NewResponse(resp), nil
}

// decodeTarget reads a row's spec, with the key and site from its columns.
func decodeTarget(r *ent.AlertTarget) (config.AlertTarget, error) {
	var t config.AlertTarget
	if err := json.Unmarshal(r.Spec, &t); err != nil {
		return t, fmt.Errorf("alert target %s: decode spec: %w", r.Key, err)
	}
	t.Key, t.Site = r.Key, r.Site
	return t, nil
}

// urlHost returns the host of a target's URL with its secrets resolved, or
// "".
func (s *Service) urlHost(ctx context.Context, scope, raw string) string {
	resolved, err := s.Secrets.Resolve(ctx, scope, raw)
	if err != nil {
		return ""
	}
	if u, err := url.Parse(resolved); err == nil {
		return u.Host
	}
	return ""
}

// withoutSecrets empties the URL and header values that aren't
// ${secret:NAME} references. Editors may change a target but not read back
// credentials that an admin, a service or the config file set.
func withoutSecrets(t config.AlertTarget) config.AlertTarget {
	if !config.HasSecretRef(t.URL) {
		t.URL = ""
	}
	if len(t.Headers) > 0 {
		h := make(map[string]string, len(t.Headers))
		for k, v := range t.Headers {
			if config.HasSecretRef(v) {
				h[k] = v
			} else {
				h[k] = ""
			}
		}
		t.Headers = h
	}
	return t
}

// storedTarget returns an API-owned alert target as saved and its site, or
// nil.
func (s *Service) storedTarget(ctx context.Context, on, key string) (*config.AlertTarget, string, error) {
	r, err := s.DB.Ent.AlertTarget.Query().Where(alerttarget.Site(on), alerttarget.Key(key), alerttarget.SourceEQ(alerttarget.SourceAPI)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	t, err := decodeTarget(r)
	if err != nil {
		return nil, "", err
	}
	return &t, r.Site, nil
}

// checkTargets rewrites the alert targets e names to canonical refs, and
// returns an error for each that doesn't exist or that e's site may not
// use.
func (s *Service) checkTargets(ctx context.Context, e *config.Endpoint) ([]error, error) {
	var errs []error
	for i := range e.Alerts {
		a := &e.Alerts[i]
		if a.Target == "" {
			continue
		}
		refs, rerrs := s.resolveRefs(ctx, config.KindAlertTarget, e.Site, "alerts", []string{a.Target})
		if len(rerrs) > 0 {
			errs = append(errs, rerrs...)
			continue
		}
		ok, err := s.exists(ctx, config.KindAlertTarget, refs[0])
		if err != nil {
			return nil, err
		}
		on, _ := config.ParseRef(refs[0])
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("unknown alert target %q", a.Target))
		case !(config.AlertTarget{Site: on}).UsableFrom(e.Site):
			errs = append(errs, fmt.Errorf("alert target %q belongs to site %s", a.Target, on))
		default:
			a.Target = refs[0]
		}
	}
	return errs, nil
}

func targetFromProto(in *adminv1.AlertTarget) config.AlertTarget {
	t := config.AlertTarget{Key: in.Key, Site: in.Site}
	switch k := in.Kind.(type) {
	case *adminv1.AlertTarget_Webhook:
		t.Type, t.URL, t.Method, t.Headers = "webhook", k.Webhook.GetUrl(), k.Webhook.GetMethod(), k.Webhook.GetHeaders()
	case *adminv1.AlertTarget_Slack:
		t.Type, t.URL = "slack", k.Slack.GetWebhookUrl()
	case *adminv1.AlertTarget_Discord:
		t.Type, t.URL = "discord", k.Discord.GetWebhookUrl()
	case *adminv1.AlertTarget_Email:
		t.Type, t.To = "email", k.Email.GetTo()
	}
	return t
}

func targetToProto(t config.AlertTarget) *adminv1.AlertTarget {
	out := &adminv1.AlertTarget{Key: t.Key, Site: t.Site}
	switch t.Type {
	case "webhook":
		out.Kind = &adminv1.AlertTarget_Webhook{Webhook: &adminv1.WebhookTarget{Url: t.URL, Method: t.Method, Headers: t.Headers}}
	case "slack":
		out.Kind = &adminv1.AlertTarget_Slack{Slack: &adminv1.ChatTarget{WebhookUrl: t.URL}}
	case "discord":
		out.Kind = &adminv1.AlertTarget_Discord{Discord: &adminv1.ChatTarget{WebhookUrl: t.URL}}
	case "email":
		out.Kind = &adminv1.AlertTarget_Email{Email: &adminv1.EmailTarget{To: t.To}}
	}
	return out
}
