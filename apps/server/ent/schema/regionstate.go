package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// RegionState is what one region's checks say about an endpoint. The
// endpoint's EndpointState is derived from those of its regions, and
// every write here happens while holding that row's lock.
type RegionState struct {
	ent.Schema
}

func (RegionState) Fields() []ent.Field {
	return []ent.Field{
		field.Int("endpoint_id"),
		field.String("region").NotEmpty(),
		field.Enum("status").Values("unknown", "up", "down").Default("unknown"),
		field.Int("consecutive_failures").Default(0),
		field.Int("consecutive_successes").Default(0),
		field.Time("last_checked_at"),
		field.Int64("last_response_time_ms").Default(0),
		field.String("last_error").Default(""),
		field.JSON("failing_alerts", []bool{}).Optional().
			Comment("Per alert index: whether this region is past the alert's failure threshold"),
		field.Bool("maintenance").Default(false).
			Comment("The last result was during maintenance, so the next one outside it restarts the counts."),
	}
}

func (RegionState) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("endpoint", Endpoint.Type).Ref("region_states").Field("endpoint_id").Unique().Required(),
	}
}

func (RegionState) Indexes() []ent.Index {
	return []ent.Index{index.Fields("endpoint_id", "region").Unique()}
}
