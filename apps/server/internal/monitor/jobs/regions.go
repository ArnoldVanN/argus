package jobs

import (
	"context"

	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/regiontoken"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/regions"
)

// WarnRegions logs the endpoints with a region that doesn't exist, and the
// declared regions without a token. The admin API refuses such an endpoint, but
// its region can be removed from the config later.
func WarnRegions(ctx context.Context, d *db.DB, declared []config.Region) error {
	keys, err := regions.New(d, declared).Keys(ctx)
	if err != nil {
		return err
	}
	rows, err := d.Ent.Endpoint.Query().
		Where(endpoint.Enabled(true)).
		Order(endpoint.BySite(), endpoint.ByKey()).
		Select(endpoint.FieldSite, endpoint.FieldKey, endpoint.FieldRegions).
		All(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		e := config.Endpoint{Regions: r.Regions}
		for _, err := range e.UnknownRegions("endpoint "+config.Ref(r.Site, r.Key), keys) {
			log.Warn().Err(err).Msg("nothing checks an endpoint from a region that doesn't exist")
		}
	}
	for _, r := range declared {
		if r.Token != "" {
			continue
		}
		issued, err := d.Ent.RegionToken.Query().Where(regiontoken.Region(r.Key)).Exist(ctx)
		if err != nil {
			return err
		}
		if !issued {
			log.Warn().Str("region", r.Key).Msg("no agent can connect from a region without a token. Set its token in the config, or issue one in the config editor")
		}
	}
	return nil
}
