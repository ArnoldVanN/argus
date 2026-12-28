// Package condition evaluates Gatus-style check conditions such as
// "[STATUS] == 200" or "len([BODY].items) > 0" against a check's outcome.
package condition

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
)

// Context is what a checker observed; placeholders resolve against it.
type Context struct {
	Status       int
	ResponseTime time.Duration
	Body         []byte
	Connected    bool
	IP           string
	// Zero when the check had no TLS.
	CertificateExpiration time.Duration
	DNSRcode              string
	// Fills in the secret references in a text.
	Secrets func(string) string
	// Masks secret values in a text. Nil when there are none.
	Redact func(string) string

	json    any
	jsonErr error
	parsed  bool
}

// Evaluate reports whether cond holds. A malformed condition is an error,
// which callers count as a failed condition.
func Evaluate(cond string, ctx *Context) (bool, error) {
	op, left, right, err := config.SplitCondition(cond)
	if err != nil {
		return false, err
	}
	l, err := ctx.resolve(left)
	if err != nil {
		return false, err
	}

	// pat() and any() only make sense on the right of == / !=.
	if inner, ok := config.CutCall(right, "pat"); ok && (op == "==" || op == "!=") {
		m, err := path.Match(ctx.fillPattern(inner), l)
		if err != nil {
			return false, fmt.Errorf("%s: %w", Placeholder(cond), err)
		}
		return m == (op == "=="), nil
	}
	if inner, ok := config.CutCall(right, "any"); ok && (op == "==" || op == "!=") {
		hit := false
		for _, v := range strings.Split(inner, ",") {
			if equal(l, ctx.fill(strings.TrimSpace(v))) {
				hit = true
				break
			}
		}
		return hit == (op == "=="), nil
	}

	r, err := ctx.resolve(right)
	if err != nil {
		return false, err
	}
	ok, err := compare(op, l, r)
	if err != nil {
		return false, fmt.Errorf("%s: %w", Placeholder(cond), err)
	}
	return ok, nil
}

// fill replaces the secret references in s with their values.
func (c *Context) fill(s string) string {
	if !config.HasSecretRef(s) {
		return s
	}
	return c.Secrets(s)
}

func (c *Context) redact(s string) string {
	if c.Redact == nil {
		return s
	}
	return c.Redact(s)
}

var escapePattern = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// fillPattern is fill for a pat() pattern, in which the values match as text.
func (c *Context) fillPattern(s string) string {
	return config.ReplaceSecretRefs(s, func(name string) string {
		return escapePattern.Replace(c.Secrets(config.SecretRef(name)))
	})
}

// Describe is cond with the value its left side resolved to, e.g.
// "[STATUS] (503) == 200", to say why a check failed. Durations read as
// such, and long values such as a whole body are cut short. The value is
// omitted if cond references a secret, since it can be the secret's.
func Describe(cond string, ctx *Context) string {
	_, left, _, err := config.SplitCondition(cond)
	if err != nil || config.HasSecretRef(cond) {
		return ctx.redact(cond)
	}
	var v string
	switch left {
	case "[RESPONSE_TIME]":
		v = ctx.ResponseTime.Round(time.Millisecond).String()
	case "[CERTIFICATE_EXPIRATION]":
		v = ctx.CertificateExpiration.Round(time.Hour).String()
		v = strings.TrimSuffix(v, "0m0s")
	default:
		if v, err = ctx.resolve(left); err != nil || v == left {
			return ctx.redact(cond)
		}
	}
	v = strings.Join(strings.Fields(ctx.redact(v)), " ")
	if r := []rune(v); len(r) > 80 {
		v = string(r[:80]) + "…"
	}
	return ctx.redact(left) + " (" + v + ")" + ctx.redact(cond[len(left):])
}

// Degrades reports whether a check that reached its target is degraded rather
// than failed when cond doesn't hold.
func Degrades(cond string, ctx *Context) bool {
	_, left, right, err := config.SplitCondition(cond)
	if err != nil {
		return false
	}
	degrading := []string{"[RESPONSE_TIME]"}
	if ctx.CertificateExpiration != 0 {
		degrading = append(degrading, "[CERTIFICATE_EXPIRATION]")
	}
	return slices.Contains(degrading, left) || slices.Contains(degrading, right)
}

// Placeholder returns the placeholder cond checks, such as "[BODY]" for
// "len([BODY].items) > 0", or an empty string without one.
func Placeholder(cond string) string {
	for _, p := range config.Placeholders {
		if strings.Contains(cond, p) {
			return p
		}
	}
	return ""
}

// resolve turns one side of a condition into a string. Literals pass through.
func (c *Context) resolve(s string) (string, error) {
	if inner, ok := config.CutCall(s, "len"); ok {
		v, err := c.resolveValue(inner)
		if err != nil {
			return "", err
		}
		switch t := v.(type) {
		case []any:
			return strconv.Itoa(len(t)), nil
		case map[string]any:
			return strconv.Itoa(len(t)), nil
		default:
			return strconv.Itoa(len(fmt.Sprint(t))), nil
		}
	}
	v, err := c.resolveValue(s)
	if err != nil {
		return "", err
	}
	switch t := v.(type) {
	case string:
		return t, nil
	case nil:
		return "", nil
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), nil
	default:
		return encodeJSON(t), nil
	}
}

func (c *Context) resolveValue(s string) (any, error) {
	switch s {
	case "[STATUS]":
		return strconv.Itoa(c.Status), nil
	case "[RESPONSE_TIME]":
		return strconv.FormatInt(c.ResponseTime.Milliseconds(), 10), nil
	case "[BODY]":
		return string(c.Body), nil
	case "[CONNECTED]":
		return strconv.FormatBool(c.Connected), nil
	case "[IP]":
		return c.IP, nil
	case "[CERTIFICATE_EXPIRATION]":
		return strconv.FormatInt(c.CertificateExpiration.Milliseconds(), 10), nil
	case "[DNS_RCODE]":
		return c.DNSRcode, nil
	}
	if p, ok := strings.CutPrefix(s, "[BODY]."); ok {
		return c.jsonPath(c.fill(p))
	}
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return nil, errors.New("condition with an unknown placeholder")
	}
	if config.HasSecretRef(s) {
		return c.fill(strings.Trim(s, `"`)), nil
	}
	// Durations on the right of [CERTIFICATE_EXPIRATION] or [RESPONSE_TIME]
	// compare as milliseconds. They take d, w and y as well as Go's units.
	if d, err := config.ParseDuration(s); err == nil && s != "" && !isNumber(s) {
		return strconv.FormatInt(d.Milliseconds(), 10), nil
	}
	return strings.Trim(s, `"`), nil
}

// jsonPath walks a dotted path like "data.items[0].name" through the body.
func (c *Context) jsonPath(p string) (any, error) {
	if !c.parsed {
		c.parsed = true
		c.jsonErr = json.Unmarshal(c.Body, &c.json)
	}
	if c.jsonErr != nil {
		return nil, fmt.Errorf("body is not JSON: %w", c.jsonErr)
	}
	cur := c.json
	for _, part := range strings.Split(p, ".") {
		name, idx := part, -1
		if i := strings.Index(part, "["); i >= 0 && strings.HasSuffix(part, "]") {
			n, err := strconv.Atoi(part[i+1 : len(part)-1])
			if err != nil {
				return nil, errors.New("bad index in a [BODY] path")
			}
			name, idx = part[:i], n
		}
		if name != "" {
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, nil
			}
			cur = m[name]
		}
		if idx >= 0 {
			a, ok := cur.([]any)
			if !ok || idx >= len(a) {
				return nil, nil
			}
			cur = a[idx]
		}
	}
	return cur, nil
}

func isNumber(s string) bool {
	_, err := strconv.ParseFloat(s, 64)
	return err == nil
}

func equal(l, r string) bool {
	if isNumber(l) && isNumber(r) {
		lf, _ := strconv.ParseFloat(l, 64)
		rf, _ := strconv.ParseFloat(r, 64)
		return lf == rf
	}
	return l == r
}

func compare(op, l, r string) (bool, error) {
	switch op {
	case "==":
		return equal(l, r), nil
	case "!=":
		return !equal(l, r), nil
	}
	lf, lerr := strconv.ParseFloat(l, 64)
	rf, rerr := strconv.ParseFloat(r, 64)
	if lerr != nil || rerr != nil {
		return false, fmt.Errorf("%s needs numbers on both sides", op)
	}
	switch op {
	case "<":
		return lf < rf, nil
	case "<=":
		return lf <= rf, nil
	case ">":
		return lf > rf, nil
	default:
		return lf >= rf, nil
	}
}

// encodeJSON returns v as JSON, with &, < and > as they are.
func encodeJSON(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSuffix(b.String(), "\n")
}
