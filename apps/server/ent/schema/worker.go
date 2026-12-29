package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Worker is a live checker: an argus worker, or an agent in another region.
// Each one heartbeats its row, and a region's endpoints are hashed over its
// live workers to find the ones each owns.
type Worker struct {
	ent.Schema
}

func (Worker) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").Immutable(),
		field.String("hostname"),
		field.String("region").Default("home"),
		field.String("version").Default(""),
		field.JSON("skipped", []SkippedEndpoint{}).Optional().
			Comment("Agents only: the endpoints of its share that it can't check."),
		field.Time("started_at"),
		field.Time("last_heartbeat"),
	}
}

func (Worker) Indexes() []ent.Index {
	return []ent.Index{index.Fields("last_heartbeat")}
}

// SkippedEndpoint is an endpoint an agent can't check, usually because it uses
// a setting that the agent's version doesn't have.
type SkippedEndpoint struct {
	Endpoint string `json:"endpoint"`
	Reason   string `json:"reason"`
}
