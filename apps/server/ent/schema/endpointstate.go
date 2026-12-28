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
		field.Enum("status").Values("unknown", "up", "degraded", "disrupted", "down").Default("unknown"),
		field.Time("last_checked_at").Optional().Nillable(),
		field.Int64("last_response_time_ms").Default(0),
		field.String("last_error").Default(""),
		field.JSON("alert_targets", []string{}).Optional().
			Comment("Per alert index: its target when this state was saved, to match the state to the alerts after they change"),
		field.JSON("downtimes", []time.Duration{}).Optional().
			Comment("Per alert index: how long the endpoint has been down in nanoseconds, without maintenance, since the alert last resolved"),
		field.JSON("triggered_alerts", []string{}).Optional().
			Comment("Per alert index: the worst status it was sent for since it triggered, empty while it isn't triggered"),
		field.JSON("awaited_regions", map[string]time.Time{}).Optional().
			Comment("Since when each region without a recent result has been expected to report"),
	}
}

func (EndpointState) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("endpoint", Endpoint.Type).Ref("state").Field("endpoint_id").Unique().Required(),
	}
}
