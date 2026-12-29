// Package secrets stores the values config references as ${secret:NAME},
// encrypted with a key derived from ARGUS_SECRETS_KEY. Each secret belongs to
// a site or to the deployment, and only definitions of the same scope
// resolve it.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"entgo.io/ent/dialect/sql"

	"github.com/ArnoldVanN/argus/apps/server/ent"
	"github.com/ArnoldVanN/argus/apps/server/ent/secret"
	"github.com/ArnoldVanN/argus/apps/server/internal/config"
	"github.com/ArnoldVanN/argus/apps/server/internal/store/db"
)

// version prefixes each value, so a later key or cipher can tell values
// apart.
const version = 1

// ErrNoKey is returned when ARGUS_SECRETS_KEY isn't set.
var ErrNoKey = errors.New("ARGUS_SECRETS_KEY isn't set, so argus has no secrets store")

// Store is nil when ARGUS_SECRETS_KEY isn't set. A nil Store resolves text
// without references and fails on any other.
type Store struct {
	db    *db.DB
	aead  cipher.AEAD
	keyID string
	// Decrypt values that Rotate hasn't sealed with the current key yet.
	previous    []cipher.AEAD
	previousIDs []string
}

// New returns nil for an empty key. previous are keys the store used
// before key, set while rotating to key.
func New(d *db.DB, key string, previous ...string) (*Store, error) {
	if key == "" {
		return nil, nil
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	id, err := fingerprint(key)
	if err != nil {
		return nil, err
	}
	s := &Store{db: d, aead: aead, keyID: id}
	for _, p := range previous {
		if p == "" || p == key {
			continue
		}
		a, err := newAEAD(p)
		if err != nil {
			return nil, err
		}
		id, err := fingerprint(p)
		if err != nil {
			return nil, err
		}
		s.previous, s.previousIDs = append(s.previous, a), append(s.previousIDs, id)
	}
	return s, nil
}

func fingerprint(key string) (string, error) {
	id, err := hkdf.Key(sha256.New, []byte(key), nil, "argus secrets key id", 8)
	return hex.EncodeToString(id), err
}

func newAEAD(key string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, []byte(key), nil, "argus secrets", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Store) Enabled() bool { return s != nil }

// KeyID is a fingerprint of ARGUS_SECRETS_KEY that replicas compare, empty
// without a key.
func (s *Store) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

// Rotating reports whether ARGUS_SECRETS_KEY_PREVIOUS is set.
func (s *Store) Rotating() bool { return s != nil && len(s.previous) > 0 }

// Scope returns the site whose secrets a definition's references resolve
// against, "" for the deployment's. Argus's config files and the deployment
// repository belong to the deployment. Definitions saved through the editor
// or the admin API, and those in a site's repository, belong to their site.
// origin is the git source a config row comes from.
func Scope(api bool, origin, site string) string {
	if api || config.SourceSite(origin) != "" {
		return site
	}
	return ""
}

// ScopeName names a scope in messages.
func ScopeName(site string) string {
	if site == "" {
		return "the deployment's secrets"
	}
	return "site " + site + "'s secrets"
}

// additional data binds a value to its row, so a value copied to another
// row doesn't decrypt.
func additional(site, name string) []byte { return []byte(site + "\x00" + name) }

func (s *Store) seal(site, name, value string) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize(), 1+s.aead.NonceSize()+len(value)+s.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{version}, nonce...)
	return s.aead.Seal(out, nonce, []byte(value), additional(site, name)), nil
}

func (s *Store) open(site, name string, data []byte) (string, error) {
	v, _, err := s.openAny(site, name, data)
	return v, err
}

// openAny decrypts with the current key, then each previous one, and
// reports whether the current key sealed the value.
func (s *Store) openAny(site, name string, data []byte) (value string, current bool, err error) {
	n := s.aead.NonceSize()
	if len(data) < 1+n || data[0] != version {
		return "", false, fmt.Errorf("secret %s in %s: unknown format", name, ScopeName(site))
	}
	for i, a := range append([]cipher.AEAD{s.aead}, s.previous...) {
		if out, err := a.Open(nil, data[1:1+n], data[1+n:], additional(site, name)); err == nil {
			return string(out), i == 0, nil
		}
	}
	hint := "Was ARGUS_SECRETS_KEY changed? Set the key it had before as ARGUS_SECRETS_KEY_PREVIOUS"
	if len(s.previous) > 0 {
		hint = "Neither ARGUS_SECRETS_KEY nor ARGUS_SECRETS_KEY_PREVIOUS is the key that encrypted it"
	}
	return "", false, fmt.Errorf("secret %s in %s can't be decrypted. %s", name, ScopeName(site), hint)
}

// Set creates or replaces a secret.
func (s *Store) Set(ctx context.Context, site, name, value string) error {
	return s.set(ctx, site, name, value, false)
}

// SetToken is Set for the value of an endpoint's token field, which
// ShowToken resolves.
func (s *Store) SetToken(ctx context.Context, site, name, value string) error {
	return s.set(ctx, site, name, value, true)
}

func (s *Store) set(ctx context.Context, site, name, value string, token bool) error {
	if s == nil {
		return ErrNoKey
	}
	if !config.ValidSecretName(name) {
		return fmt.Errorf("secret name %q must match %s", name, config.SecretNamePattern)
	}
	if value == "" {
		return errors.New("a secret needs a value")
	}
	sealed, err := s.seal(site, name, value)
	if err != nil {
		return err
	}
	return s.db.Ent.Secret.Create().SetSite(site).SetName(name).SetValue(sealed).SetPushToken(token).
		OnConflict(sql.ConflictColumns(secret.FieldSite, secret.FieldName)).
		Update(func(u *ent.SecretUpsert) {
			u.UpdateValue().UpdateUpdatedAt()
			if token {
				u.UpdatePushToken()
			}
		}).
		Exec(ctx)
}

// Snapshot returns a function that restores site's secret called name as
// it is now, deleting it if it doesn't exist yet.
func (s *Store) Snapshot(ctx context.Context, site, name string) (restore func(context.Context) error, err error) {
	if s == nil {
		return nil, ErrNoKey
	}
	row, err := s.db.Ent.Secret.Query().Where(secret.Site(site), secret.Name(name)).Only(ctx)
	if ent.IsNotFound(err) {
		return func(ctx context.Context) error {
			_, err := s.Delete(ctx, site, name)
			return err
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		return s.db.Ent.Secret.Create().SetSite(site).SetName(name).
			SetValue(row.Value).SetPushToken(row.PushToken).SetUpdatedAt(row.UpdatedAt).
			OnConflict(sql.ConflictColumns(secret.FieldSite, secret.FieldName)).
			Update(func(u *ent.SecretUpsert) { u.UpdateValue().UpdatePushToken().UpdateUpdatedAt() }).
			Exec(ctx)
	}, nil
}

// Delete reports whether the secret existed.
func (s *Store) Delete(ctx context.Context, site, name string) (bool, error) {
	if s == nil {
		return false, ErrNoKey
	}
	n, err := s.db.Ent.Secret.Delete().Where(secret.Site(site), secret.Name(name)).Exec(ctx)
	return n > 0, err
}

// List returns every secret without its value, by site, then name.
func (s *Store) List(ctx context.Context) ([]*ent.Secret, error) {
	if s == nil {
		return nil, nil
	}
	return s.db.Ent.Secret.Query().
		Select(secret.FieldSite, secret.FieldName, secret.FieldCreatedAt, secret.FieldUpdatedAt).
		Order(ent.Asc(secret.FieldSite), ent.Asc(secret.FieldName)).
		All(ctx)
}

// Exists reports whether site has a secret called name.
func (s *Store) Exists(ctx context.Context, site, name string) (bool, error) {
	if s == nil {
		return false, nil
	}
	return s.db.Ent.Secret.Query().Where(secret.Site(site), secret.Name(name)).Exist(ctx)
}

// values decrypts the secrets of site that the texts reference.
func (s *Store) values(ctx context.Context, site string, texts ...string) (map[string]string, error) {
	names := refs(texts)
	if len(names) == 0 {
		return nil, nil
	}
	if s == nil {
		return nil, ErrNoKey
	}
	rows, err := s.db.Ent.Secret.Query().Where(secret.Site(site), secret.NameIn(names...)).All(ctx)
	if err != nil {
		return nil, err
	}
	sealed := make(map[string][]byte, len(rows))
	for _, r := range rows {
		sealed[r.Name] = r.Value
	}
	return s.decrypt(site, names, sealed)
}

// decrypt returns the values of site's secrets called names. sealed holds the
// encrypted ones by name.
func (s *Store) decrypt(site string, names []string, sealed map[string][]byte) (map[string]string, error) {
	out := make(map[string]string, len(names))
	var errs []error
	for _, n := range names {
		data, ok := sealed[n]
		if !ok {
			errs = append(errs, missing(site, n))
			continue
		}
		v, err := s.open(site, n, data)
		if err != nil {
			return nil, err
		}
		out[n] = v
	}
	return out, errors.Join(errs...)
}

// Loaded holds the encrypted secrets of some sites, to resolve many endpoints
// with one query.
type Loaded struct {
	store  *Store
	sealed map[string]map[string][]byte // by site, then name
}

// Revision changes when the values of sites' secrets do, or whether they can be
// decrypted.
func (s *Store) Revision(ctx context.Context, sites []string) (string, error) {
	if s == nil {
		return "", nil
	}
	rows, err := s.db.Ent.Secret.Query().
		Where(secret.SiteIn(sites...)).
		Order(secret.ByID()).
		Select(secret.FieldUpdatedAt).
		All(ctx)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(fmt.Appendln(nil, s.keyID, s.previousIDs))
	for _, r := range rows {
		h.Write(fmt.Appendln(nil, r.ID, r.UpdatedAt.UnixMicro()))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Store) Load(ctx context.Context, sites []string) (*Loaded, error) {
	l := &Loaded{store: s, sealed: map[string]map[string][]byte{}}
	if s == nil {
		return l, nil
	}
	rows, err := s.db.Ent.Secret.Query().Where(secret.SiteIn(sites...)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if l.sealed[r.Site] == nil {
			l.sealed[r.Site] = map[string][]byte{}
		}
		l.sealed[r.Site][r.Name] = r.Value
	}
	return l, nil
}

// EndpointValues returns the values of site's secrets that e references, by
// name.
func (l *Loaded) EndpointValues(site string, e *config.Endpoint) (map[string]string, error) {
	names := refs(endpointTexts(e))
	if len(names) == 0 {
		return nil, nil
	}
	if l.store == nil {
		return nil, ErrNoKey
	}
	return l.store.decrypt(site, names, l.sealed[site])
}

func missing(site, name string) error {
	if !config.ValidSecretName(name) {
		return fmt.Errorf("%s: secret names must match %s", config.SecretRef(name), config.SecretNamePattern)
	}
	return fmt.Errorf("%s isn't in %s", config.SecretRef(name), ScopeName(site))
}

// Resolve replaces the references in text with the values of site's
// secrets.
func (s *Store) Resolve(ctx context.Context, site, text string) (string, error) {
	v, err := s.values(ctx, site, text)
	if err != nil || v == nil {
		return text, err
	}
	return config.ReplaceSecretRefs(text, func(n string) string { return v[n] }), nil
}

// ShowToken resolves an endpoint's push token for the editor's push URL.
// Only a token that is one reference to a secret stored with SetToken
// resolves, so a token can't reveal another secret. Any other reference is
// returned as it is.
func (s *Store) ShowToken(ctx context.Context, site, text string) string {
	names := config.SecretRefs(text)
	if s == nil || len(names) != 1 || config.SecretRef(names[0]) != text {
		return text
	}
	row, err := s.db.Ent.Secret.Query().Where(secret.Site(site), secret.Name(names[0]), secret.PushToken(true)).Only(ctx)
	if err != nil {
		return text
	}
	v, err := s.open(site, row.Name, row.Value)
	if err != nil {
		return text
	}
	return v
}

// Missing returns an error for each reference in texts that site has no
// secret for.
func (s *Store) Missing(ctx context.Context, site string, texts ...string) error {
	names := refs(texts)
	if len(names) == 0 {
		return nil
	}
	if s == nil {
		return ErrNoKey
	}
	have, err := s.db.Ent.Secret.Query().Where(secret.Site(site), secret.NameIn(names...)).Select(secret.FieldName).Strings(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range names {
		if !slices.Contains(have, n) {
			errs = append(errs, missing(site, n))
		}
	}
	return errors.Join(errs...)
}

// Redact replaces the secret values a resolve used with their references,
// for text that may quote them, such as an error naming the URL a check
// requested.
type Redact func(string) string

func keep(s string) string { return s }

// minRedact skips values so short that masking them would garble
// unrelated text.
const minRedact = 6

// ResolveEndpoint resolves the references in e's URL, body, token and
// header values. Its conditions keep theirs, which fill resolves.
func (s *Store) ResolveEndpoint(ctx context.Context, site string, e *config.Endpoint) (fill func(string) string, redact Redact, err error) {
	v, err := s.values(ctx, site, endpointTexts(e)...)
	if err != nil {
		return keep, keep, err
	}
	fill, redact = FillEndpoint(e, v)
	return fill, redact, nil
}

// FillEndpoint is ResolveEndpoint with the values of the secrets e references,
// by name.
func FillEndpoint(e *config.Endpoint, values map[string]string) (fill func(string) string, redact Redact) {
	e.Headers = maps.Clone(e.Headers)
	return replace(values, e.Headers, &e.URL, &e.Body, &e.Token)
}

// endpointTexts returns the fields of e that can reference secrets.
func endpointTexts(e *config.Endpoint) []string {
	texts := append([]string{e.URL, e.Body, e.Token}, e.Conditions...)
	return slices.AppendSeq(texts, maps.Values(e.Headers))
}

// ResolveTarget resolves the references in t's URL and header values.
func (s *Store) ResolveTarget(ctx context.Context, site string, t *config.AlertTarget) (Redact, error) {
	t.Headers = maps.Clone(t.Headers)
	v, err := s.values(ctx, site, slices.AppendSeq([]string{t.URL}, maps.Values(t.Headers))...)
	if err != nil {
		return keep, err
	}
	_, redact := replace(v, t.Headers, &t.URL)
	return redact, nil
}

// replace replaces the references to v's secrets in headers and fields. fill
// does the same for a text, but trims the values, since a pasted secret can
// end in a line break.
func replace(v map[string]string, headers map[string]string, fields ...*string) (fill func(string) string, redact Redact) {
	if len(v) == 0 {
		return keep, keep
	}
	for _, f := range fields {
		*f = config.ReplaceSecretRefs(*f, func(n string) string { return v[n] })
	}
	for k, h := range headers {
		headers[k] = config.ReplaceSecretRefs(h, func(n string) string { return v[n] })
	}
	trimmed := make(map[string]string, len(v))
	for n, value := range v {
		trimmed[n] = strings.TrimSpace(value)
	}
	fill = func(t string) string {
		return config.ReplaceSecretRefs(t, func(n string) string { return trimmed[n] })
	}
	// Longest first, so a value that contains another is masked whole.
	names := slices.SortedFunc(maps.Keys(trimmed), func(a, b string) int { return len(trimmed[b]) - len(trimmed[a]) })
	var pairs []string
	for _, n := range names {
		// Unescaping a text also changes a value in it that has a backslash.
		for _, value := range []string{trimmed[n], unescapeJSON(trimmed[n])} {
			if len(value) >= minRedact {
				pairs = append(pairs, value, config.SecretRef(n))
			}
		}
	}
	mask := strings.NewReplacer(pairs...).Replace
	redact = func(t string) string {
		// JSON can escape a character in several ways, so the values are
		// searched for in the unescaped text.
		unescaped := unescapeJSON(t)
		if masked := mask(unescaped); masked != unescaped {
			return masked
		}
		return mask(t)
	}
	return fill, redact
}

var jsonEscapes = regexp.MustCompile(`(\\u[0-9a-fA-F]{4})+|\\["\\/bfnrt]`)

func unescapeJSON(s string) string {
	return jsonEscapes.ReplaceAllStringFunc(s, func(escaped string) string {
		var text string
		if err := json.Unmarshal([]byte(`"`+escaped+`"`), &text); err != nil {
			return escaped
		}
		return text
	})
}

// refs returns the names texts reference, sorted, without repeats.
func refs(texts []string) []string {
	var names []string
	for _, t := range texts {
		names = append(names, config.SecretRefs(t)...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}
