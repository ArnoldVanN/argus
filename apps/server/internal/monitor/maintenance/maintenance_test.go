package maintenance

import (
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
)

func windowOf(m config.Maintenance, s config.Schedule) window { return window{m, s} }

func TestOverlap(t *testing.T) {
	at := func(hhmm string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-12-28T"+hhmm+":00Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	window := func(start, end string) config.Maintenance {
		m := config.Maintenance{Endpoints: []string{"api"}, Start: at(start).Format(time.RFC3339)}
		if end != "" {
			m.End = at(end).Format(time.RFC3339)
		}
		return m
	}
	daily := config.Maintenance{Endpoints: []string{"api"}, Every: []string{"daily"}, Start: "10:00", Duration: config.Duration(time.Hour)}
	other := window("10:00", "11:00")
	other.Endpoints = []string{"web"}
	for _, tc := range []struct {
		name    string
		windows []config.Maintenance
		from    time.Time
		want    time.Duration
	}{
		{"no windows", nil, at("09:00"), 0},
		{"inside", []config.Maintenance{window("10:05", "10:55")}, at("10:00"), 50 * time.Minute},
		{"started before", []config.Maintenance{window("08:00", "10:15")}, at("10:00"), 15 * time.Minute},
		{"open-ended", []config.Maintenance{window("11:30", "")}, at("10:00"), 30 * time.Minute},
		{"already over", []config.Maintenance{window("08:00", "09:00")}, at("10:00"), 0},
		{"overlapping", []config.Maintenance{window("10:00", "11:00"), window("10:30", "11:30")}, at("09:00"), 90 * time.Minute},
		{"nested", []config.Maintenance{window("10:15", "10:30"), window("10:00", "11:00")}, at("09:00"), time.Hour},
		{"apart", []config.Maintenance{window("11:00", "11:10"), window("10:00", "10:10")}, at("09:00"), 20 * time.Minute},
		{"daily, over two days", []config.Maintenance{daily}, at("09:00").AddDate(0, 0, -1), 2 * time.Hour},
		{"another endpoint", []config.Maintenance{other}, at("09:00"), 0},
	} {
		s := &Set{}
		for _, m := range tc.windows {
			sched, err := m.Schedule()
			if err != nil {
				t.Fatal(err)
			}
			s.windows = append(s.windows, windowOf(m, sched))
		}
		if got := s.Overlap("api", tc.from, at("12:00")); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	if got := (*Set)(nil).Overlap("api", at("09:00"), at("12:00")); got != 0 {
		t.Errorf("nil set: %s, want none", got)
	}
}
