package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

// EndpointState is the current status of an endpoint, derived from the
// RegionState of each region that checks it. Workers lock the row while they
// apply a result, so results that land together are applied one by one.
type EndpointState struct {
	ent.Schema
}

func (EndpointState) Fields() []ent.Field {
	return []ent.Field{
		field.Int("endpoint_id").Unique(),
		field.Enum("status").Values("unknown", "up", "disrupted", "down").Default("unknown"),
		field.Time("last_checked_at").Optional().Nillable(),
		field.Int64("last_response_time_ms").Default(0),
		field.String("last_error").Default(""),
		field.Time("changed_at").Default(time.Now),
		field.JSON("triggered_alerts", []bool{}).Optional().
			Comment("Per alert index: whether it is currently triggered"),
		field.JSON("awaited_regions", map[string]time.Time{}).Optional().
			Comment("Since when each region without a recent result has been expected to report"),
	}
}

func (EndpointState) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("endpoint", Endpoint.Type).Ref("state").Field("endpoint_id").Unique().Required(),
	}
}
