package config

import (
	"fmt"
	"slices"
	"strings"
)

// HomeRegion is where the argus workers run, next to the database.
const HomeRegion = "home"

// AllRegions is the region of rollups that cover the endpoint as a whole.
const AllRegions = ""

// regions are those with a checker. An endpoint in any other region would
// silently never be checked.
var regions = []string{HomeRegion}

const defaultQuorum = 2

// CheckRegions returns the regions that check e.
func (e *Endpoint) CheckRegions() []string {
	if len(e.Regions) == 0 {
		return []string{HomeRegion}
	}
	return e.Regions
}

// RegionQuorum returns how many of the reporting regions must be failing
// for e to be down. It's capped at reporting, so an endpoint whose other
// regions went silent can still go down.
func (e *Endpoint) RegionQuorum(reporting int) int {
	q := e.Quorum
	if q == 0 {
		q = defaultQuorum
	}
	return min(q, reporting)
}

func (e Endpoint) validateRegions(where string) []error {
	var errs []error
	seen := map[string]bool{}
	for _, r := range e.Regions {
		if !slices.Contains(regions, r) {
			errs = append(errs, fmt.Errorf("%s: unknown region %q, must be one of: %s", where, r, strings.Join(regions, ", ")))
		}
		if seen[r] {
			errs = append(errs, fmt.Errorf("%s: duplicate region %q", where, r))
		}
		seen[r] = true
	}
	if n := len(e.CheckRegions()); e.Quorum < 0 || e.Quorum > n {
		errs = append(errs, fmt.Errorf("%s: quorum must be between 1 and the number of regions, %d", where, n))
	}
	if slices.ContainsFunc(e.Regions, func(r string) bool { return r != HomeRegion }) {
		if e.Type == "push" {
			errs = append(errs, fmt.Errorf("%s: push endpoints can only use region %q, since pings are sent to Argus itself", where, HomeRegion))
		}
		if e.Client != nil && e.Client.TLS != nil {
			errs = append(errs, fmt.Errorf("%s: client.tls names files on Argus's disk, so it only works in region %q", where, HomeRegion))
		}
	}
	return errs
}
