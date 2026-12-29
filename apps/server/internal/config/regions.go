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

const defaultQuorum = 2

// MinRegionToken keeps region tokens out of guessing range.
const MinRegionToken = 32

// Region is a place other than HomeRegion that endpoints are checked from, by
// agents that authenticate with Token or one that argus issued.
type Region struct {
	Key   string `yaml:"key,omitempty"`
	Token string `yaml:"token,omitempty"`
	// Keys of the alert targets that its alerts are sent to.
	AlertTargets []string `yaml:"alertTargets,omitempty"`
}

func (c *Config) validateRegions() []error {
	var errs []error
	keys, tokens := map[string]bool{HomeRegion: true}, map[string]bool{}
	for i, r := range c.Regions {
		where := fmt.Sprintf("regions[%d]", i)
		if !ValidKey(r.Key) {
			errs = append(errs, fmt.Errorf("%s: key must match %s", where, keyPattern))
		} else {
			where += fmt.Sprintf(" (%s)", r.Key)
		}
		switch {
		case r.Key == HomeRegion:
			errs = append(errs, fmt.Errorf("%s: %q is the region of the argus workers", where, HomeRegion))
		case keys[r.Key]:
			errs = append(errs, fmt.Errorf("%s: duplicate key", where))
		}
		keys[r.Key] = true
		for _, key := range r.AlertTargets {
			if !slices.ContainsFunc(c.AlertTargets, func(t AlertTarget) bool { return t.Key == key && t.Site == "" }) {
				errs = append(errs, fmt.Errorf("%s: %w", where, UnknownRegionTarget(key)))
			}
		}
		switch {
		case r.Token == "":
			continue
		case HasSecretRef(r.Token):
			errs = append(errs, fmt.Errorf("%s: token can't reference a stored secret. Reference an environment variable as ${NAME} instead", where))
		case len(r.Token) < MinRegionToken:
			errs = append(errs, fmt.Errorf("%s: token must have at least %d characters. Generate one with `openssl rand -hex 32`", where, MinRegionToken))
		case tokens[r.Token]:
			errs = append(errs, fmt.Errorf("%s: token is also another region's", where))
		}
		tokens[r.Token] = true
	}
	return errs
}

// UnknownRegionTarget is the error for a region whose alert target key isn't
// one it can use.
func UnknownRegionTarget(key string) error {
	return fmt.Errorf("unknown alert target %q. A region can only use targets without a site", key)
}

func (c *Config) regionKeys() []string {
	var keys []string
	for _, r := range c.Regions {
		keys = append(keys, r.Key)
	}
	return keys
}

// UnknownRegions returns an error for each region of e that is neither
// HomeRegion nor in regions. No agent checks e from there.
func (e *Endpoint) UnknownRegions(where string, regions []string) []error {
	known := append([]string{HomeRegion}, regions...)
	var errs []error
	for _, r := range e.Regions {
		if !slices.Contains(known, r) {
			errs = append(errs, fmt.Errorf("%s: unknown region %q, must be one of: %s", where, r, strings.Join(known, ", ")))
		}
	}
	return errs
}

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
