package jobs

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent/alerttarget"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
)

// WarnAlertTargets logs the endpoints and regions with an alert target that
// doesn't exist. The admin API refuses to save one, but its target can be
// removed from the config later.
func WarnAlertTargets(ctx context.Context, d *db.DB, declared []config.Region) error {
	targets, err := d.Ent.AlertTarget.Query().Select(alerttarget.FieldSite, alerttarget.FieldKey).All(ctx)
	if err != nil {
		return err
	}
	exists := map[string]bool{}
	for _, t := range targets {
		exists[config.Ref(t.Site, t.Key)] = true
	}

	endpoints, err := d.Ent.Endpoint.Query().
		Where(endpoint.Enabled(true)).
		Order(endpoint.BySite(), endpoint.ByKey()).
		Select(endpoint.FieldSite, endpoint.FieldKey, endpoint.FieldSpec).
		All(ctx)
	if err != nil {
		return err
	}
	for _, e := range endpoints {
		ref := config.Ref(e.Site, e.Key)
		var spec config.Endpoint
		if err := json.Unmarshal(e.Spec, &spec); err != nil {
			return fmt.Errorf("endpoint %s: %w", ref, err)
		}
		for _, a := range spec.Alerts {
			if !exists[a.Target] {
				log.Warn().Str("endpoint", ref).Str("alertTarget", a.Target).Msg("an endpoint's alerts aren't sent to an alert target that doesn't exist")
			}
		}
	}

	all, err := regions.New(d, declared).All(ctx)
	if err != nil {
		return err
	}
	for _, r := range all {
		for _, target := range r.AlertTargets {
			if !exists[target] {
				log.Warn().Str("region", r.Key).Str("alertTarget", target).Msg("a region's alerts aren't sent to an alert target that doesn't exist")
			}
		}
	}
	return nil
}
