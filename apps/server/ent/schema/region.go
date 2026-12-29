package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Region is a region created through the admin API. Those declared in the
// config file have no row.
type Region struct {
	ent.Schema
}

func (Region) Fields() []ent.Field {
	return []ent.Field{
		field.String("key").NotEmpty().Unique().Immutable(),
		field.Strings("alert_targets").Optional().
			Comment("Keys of the alert targets that its alerts are sent to."),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

// RegionConnection is the state of a region's agents that its alerts were last
// sent for. A region has no row until an agent connects for the first time.
type RegionConnection struct {
	ent.Schema
}

func (RegionConnection) Fields() []ent.Field {
	return []ent.Field{
		field.String("region").NotEmpty().Unique().Immutable(),
		field.Time("last_seen_at").
			Comment("When an agent was last connected."),
		field.Bool("lost").Default(false).
			Comment("Whether no agent has been connected for long enough to alert."),
		field.Strings("lost_targets").Optional().
			Comment("The alert targets that were told it's lost."),
		field.Bool("degraded").Default(false).
			Comment("Whether its agents have been unable to check some of its endpoints for long enough to alert."),
		field.Strings("degraded_targets").Optional().
			Comment("The alert targets that were told it's degraded."),
	}
}

// RegionToken is a token argus issued for the agents of a region, which can
// also be one from the config file.
type RegionToken struct {
	ent.Schema
}

func (RegionToken) Fields() []ent.Field {
	return []ent.Field{
		field.String("region").NotEmpty().Immutable(),
		field.String("name").NotEmpty().Immutable(),
		field.String("prefix").NotEmpty().Immutable().
			Comment("The start of the token, to recognize it by."),
		field.String("hash").NotEmpty().Unique().Immutable().Sensitive().
			Comment("Hex SHA-256 of the token."),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("last_used_at").Optional().Nillable(),
	}
}

func (RegionToken) Indexes() []ent.Index {
	return []ent.Index{index.Fields("region")}
}
