package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/rs/zerolog/log"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/endpoint"
	"github.com/ArnoldVanN/argus/apps/server/ent/schema"
	entworker "github.com/ArnoldVanN/argus/apps/server/ent/worker"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/monitor/cluster"
	"github.com/ArnoldVanN/argus/apps/server/internal/secrets"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
)

// Share is a worker's part of the endpoints checked from its region.
type Share struct {
	// Without their specs, which Load reads.
	rows []*ent.Endpoint
	// Revision changes with the endpoints in the share and their definitions.
	Revision [32]byte
	// LiveWorkers is how many workers divide the region's endpoints.
	LiveWorkers int
}

// Member is a worker or agent of a region.
type Member struct {
	ID, Region, Hostname string
	// Version and Skipped are only set for agents.
	Version string
	Skipped []schema.SkippedEndpoint
}

// Claim heartbeats m and returns its share of the endpoints checked from its
// region.
func Claim(ctx context.Context, d *db.DB, m Member) (Share, error) {
	now := time.Now()
	// Upsert, so a worker whose row was cleaned up after a long DB outage
	// comes back.
	if err := d.Ent.Worker.Create().
		SetID(m.ID).SetRegion(m.Region).SetHostname(m.Hostname).SetVersion(m.Version).SetSkipped(m.Skipped).
		SetStartedAt(now).SetLastHeartbeat(now).
		OnConflictColumns(entworker.FieldID).
		UpdateLastHeartbeat().
		UpdateSkipped().
		Exec(ctx); err != nil {
		return Share{}, err
	}
	workers, err := d.Ent.Worker.Query().
		Where(entworker.Region(m.Region), entworker.LastHeartbeatGT(now.Add(-LiveTimeout))).
		IDs(ctx)
	if err != nil {
		return Share{}, err
	}
	rows, err := d.Ent.Endpoint.Query().
		Where(endpoint.Enabled(true), endpoint.Paused(false), func(s *sql.Selector) {
			s.Where(sqljson.ValueContains(s.C(endpoint.FieldRegions), m.Region))
		}).
		Order(endpoint.ByID()).
		Select(endpoint.FieldSite, endpoint.FieldKey, endpoint.FieldSource, endpoint.FieldOrigin, endpoint.FieldUpdatedAt).
		All(ctx)
	if err != nil {
		return Share{}, err
	}
	share := Share{LiveWorkers: len(workers)}
	h := sha256.New()
	for _, e := range rows {
		// By ref, since keys are only unique within a site.
		if cluster.Owner(config.Ref(e.Site, e.Key), workers) == m.ID {
			share.rows = append(share.rows, e)
			h.Write(fmt.Appendln(nil, e.ID, e.UpdatedAt.UnixMicro()))
		}
	}
	share.Revision = [32]byte(h.Sum(nil))
	return share, nil
}

// SecretScopes returns whose secrets the endpoints' references resolve against.
func (s Share) SecretScopes() []string {
	var scopes []string
	for _, e := range s.rows {
		scopes = append(scopes, secretScope(e))
	}
	slices.Sort(scopes)
	return slices.Compact(scopes)
}

// Load reads the endpoints, ordered by ID.
func (s Share) Load(ctx context.Context, d *db.DB) ([]Assignment, error) {
	ids := make([]int, 0, len(s.rows))
	for _, e := range s.rows {
		ids = append(ids, e.ID)
	}
	rows, err := d.Ent.Endpoint.Query().Where(endpoint.IDIn(ids...)).Order(endpoint.ByID()).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Assignment, 0, len(rows))
	for _, e := range rows {
		a := Assignment{Row: e}
		if err := json.Unmarshal(e.Spec, &a.Spec); err != nil {
			log.Error().Err(err).Str("endpoint", config.Ref(e.Site, e.Key)).Msg("bad endpoint spec")
			continue
		}
		a.Spec.Site = e.Site
		out = append(out, a)
	}
	return out, nil
}

// Assignment is an endpoint a worker has to check.
type Assignment struct {
	Row  *ent.Endpoint
	Spec config.Endpoint
}

// SecretScope returns whose secrets the endpoint's references resolve against.
func (a *Assignment) SecretScope() string { return secretScope(a.Row) }

func secretScope(e *ent.Endpoint) string {
	return secrets.Scope(e.Source == endpoint.SourceAPI, e.Origin, e.Site)
}

// FromConfigFiles reports whether the operator wrote the endpoint in argus's
// config files, so its checks may connect anywhere.
func (a *Assignment) FromConfigFiles() bool {
	return a.Row.Source == endpoint.SourceConfig && a.Row.Origin == ""
}
