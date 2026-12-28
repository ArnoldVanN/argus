// Package rounds decides what the results of one slot, from every region that
// checked the endpoint in it, count as together.
package rounds

import (
	"context"
	"fmt"

	"github.com/ArnoldVanN/argus/apps/server/ent"
)

// Query returns a query with one row per round that has a result matching
// where. checks, successes and maintenance are each 0 or 1.
//
// A round fails when enough regions failed. It isn't counted when every result
// failed but too few regions reported. One result during maintenance makes the
// whole round maintenance.
//
// checked_at is that of the result stored first, so it stays the same when a
// slower region's result with an earlier time is added.
func Query(where string) string {
	return `
SELECT endpoint_id, slot, checked_at,
       (NOT maintenance AND (failures >= quorum OR failures < results))::int AS checks,
       (NOT maintenance AND failures < quorum AND failures < results)::int AS successes,
       maintenance::int AS maintenance, rt_avg_ms, rt_min_ms, rt_max_ms
FROM (
  SELECT r.endpoint_id, r.slot, (array_agg(r.checked_at ORDER BY r.id))[1] AS checked_at,
         bool_or(r.maintenance) AS maintenance, max(r.quorum) AS quorum,
         count(*) AS results, count(*) FILTER (WHERE NOT r.success) AS failures,
         round(avg(r.response_time_ms) FILTER (WHERE r.success)) AS rt_avg_ms,
         min(r.response_time_ms) FILTER (WHERE r.success) AS rt_min_ms,
         max(r.response_time_ms) FILTER (WHERE r.success) AS rt_max_ms
  FROM (SELECT DISTINCT endpoint_id, slot FROM results WHERE ` + where + `) matching
  JOIN results r USING (endpoint_id, slot)
  GROUP BY r.endpoint_id, r.slot
) slots`
}

// Counts is what a round adds to the endpoint's history.
type Counts struct {
	Checks, Successes, Maintenance int32
}

// Count returns the counts of one round, all 0 without results.
func Count(ctx context.Context, tx *ent.Tx, endpointID int, slot int64) (Counts, error) {
	var c Counts
	rows, err := tx.QueryContext(ctx, `SELECT checks, successes, maintenance FROM (`+
		Query(`endpoint_id = $1 AND slot = $2`)+`) rounds`, endpointID, slot)
	if err != nil {
		return c, fmt.Errorf("count round: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&c.Checks, &c.Successes, &c.Maintenance); err != nil {
			return c, fmt.Errorf("count round: %w", err)
		}
	}
	return c, rows.Err()
}
