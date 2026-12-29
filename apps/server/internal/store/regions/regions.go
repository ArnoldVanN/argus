// Package regions knows the regions agents check from, those declared in the
// config file and those created through the admin API, and the tokens of both.
package regions

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/region"
	"github.com/ArnoldVanN/argus/apps/server/ent/regiontoken"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
)

const (
	// marker starts every token argus issues.
	marker    = "argus_region_"
	prefixLen = len(marker) + 12
	// last_used_at is only written this often, not on every call.
	touchEvery = time.Minute
)

var (
	// ErrInvalidToken means the token doesn't exist or was revoked, or its
	// region no longer exists.
	ErrInvalidToken = errors.New("invalid region token")
	ErrNotFound     = errors.New("region not found")
)

type Store struct {
	db       *db.DB
	declared []config.Region
	// Config tokens are looked up by hash, so the time taken doesn't depend on
	// how much of a token is right.
	byHash map[string]string
}

func New(d *db.DB, declared []config.Region) *Store {
	s := &Store{db: d, declared: declared, byHash: map[string]string{}}
	for _, r := range declared {
		if r.Token != "" {
			s.byHash[hash(r.Token)] = r.Key
		}
	}
	return s
}

func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Declared returns the config file's region with key, or nil.
func (s *Store) Declared(key string) *config.Region {
	i := slices.IndexFunc(s.declared, func(r config.Region) bool { return r.Key == key })
	if i < 0 {
		return nil
	}
	return &s.declared[i]
}

// All returns the regions besides config.HomeRegion, by key. The config file's
// definition applies to a region that was also created through the admin API.
func (s *Store) All(ctx context.Context) ([]config.Region, error) {
	rows, err := s.db.Ent.Region.Query().All(ctx)
	if err != nil {
		return nil, err
	}
	all := slices.Clone(s.declared)
	for _, r := range rows {
		if s.Declared(r.Key) == nil {
			all = append(all, config.Region{Key: r.Key, AlertTargets: r.AlertTargets})
		}
	}
	slices.SortFunc(all, func(a, b config.Region) int { return strings.Compare(a.Key, b.Key) })
	return all, nil
}

// Keys returns the keys of All.
func (s *Store) Keys(ctx context.Context) ([]string, error) {
	all, err := s.All(ctx)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(all))
	for i, r := range all {
		keys[i] = r.Key
	}
	return keys, nil
}

// Lock keeps the regions from being deleted until tx ends. ErrNotFound if one
// doesn't exist.
func (s *Store) Lock(ctx context.Context, tx *ent.Tx, keys []string) error {
	for _, key := range keys {
		if key == config.HomeRegion || s.Declared(key) != nil {
			continue
		}
		q := tx.Region.Query().Where(region.Key(key))
		q.Modify(func(sel *entsql.Selector) { sel.ForShare() })
		if _, err := q.Only(ctx); ent.IsNotFound(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, key)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// Authenticate returns the region that token is for, or ErrInvalidToken.
func (s *Store) Authenticate(ctx context.Context, token string) (string, error) {
	h := hash(token)
	if key, ok := s.byHash[h]; ok {
		return key, nil
	}
	if !strings.HasPrefix(token, marker) {
		return "", ErrInvalidToken
	}
	var (
		id       int
		key      string
		lastUsed sql.NullTime
		// Whether its region was created through the admin API.
		fromAPI bool
	)
	err := s.db.SQL.QueryRowContext(ctx, `
SELECT id, region, last_used_at, EXISTS (SELECT 1 FROM regions WHERE key = region)
FROM region_tokens WHERE hash = $1`, h).Scan(&id, &key, &lastUsed, &fromAPI)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !fromAPI && s.Declared(key) == nil) {
		return "", ErrInvalidToken
	}
	if err != nil {
		return "", fmt.Errorf("look up region token: %w", err)
	}
	if now := time.Now(); now.Sub(lastUsed.Time) >= touchEvery {
		if err := s.db.Ent.RegionToken.Update().Where(regiontoken.ID(id)).SetLastUsedAt(now).Exec(ctx); err != nil {
			return "", fmt.Errorf("update region token: %w", err)
		}
	}
	return key, nil
}

// Issue creates a token for the region and returns it with its row, which only
// has its hash. ErrNotFound without such a region.
func (s *Store) Issue(ctx context.Context, key, name string) (string, *ent.RegionToken, error) {
	tx, err := s.db.Ent.Tx(ctx)
	if err != nil {
		return "", nil, err
	}
	defer tx.Rollback()
	// A concurrent Delete would miss the new token.
	if err := s.Lock(ctx, tx, []string{key}); err != nil {
		return "", nil, err
	}
	token := newToken()
	row, err := tx.RegionToken.Create().
		SetRegion(key).SetName(name).SetPrefix(token[:prefixLen]).SetHash(hash(token)).
		Save(ctx)
	if err != nil {
		return "", nil, err
	}
	return token, row, tx.Commit()
}

// newToken returns the marker, 12 random characters that identify the token,
// a dot and the 256 random bits that are its secret.
func newToken() string {
	b := make([]byte, 9+32)
	_, _ = rand.Read(b)
	return marker + base64.RawURLEncoding.EncodeToString(b[:9]) + "." + base64.RawURLEncoding.EncodeToString(b[9:])
}

// Delete deletes a region created through the admin API, if it exists, and its
// tokens. It waits for the transactions that hold Lock on the region.
func Delete(ctx context.Context, tx *ent.Tx, key string) error {
	if _, err := tx.Region.Delete().Where(region.Key(key)).Exec(ctx); err != nil {
		return err
	}
	_, err := tx.RegionToken.Delete().Where(regiontoken.Region(key)).Exec(ctx)
	return err
}
