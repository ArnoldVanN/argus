package config

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// Placeholders are the values of a check that a condition can compare.
var Placeholders = []string{"[STATUS]", "[RESPONSE_TIME]", "[BODY]", "[CONNECTED]", "[IP]", "[CERTIFICATE_EXPIRATION]", "[DNS_RCODE]"}

var operators = []string{"==", "!=", "<=", ">=", "<", ">"}

// SplitCondition splits cond around its first operator.
func SplitCondition(cond string) (op, left, right string, err error) {
	at := len(cond)
	for _, o := range operators {
		if i := strings.Index(cond, " "+o+" "); i >= 0 && i < at {
			op, at = o, i
		}
	}
	if op == "" {
		return "", "", "", errors.New("condition without an operator, which needs spaces around it")
	}
	return op, strings.TrimSpace(cond[:at]), strings.TrimSpace(cond[at+len(op)+2:]), nil
}

// CutCall returns the argument of s if it's a call to the function name, such
// as "a*" for "pat(a*)".
func CutCall(s, name string) (arg string, ok bool) {
	if strings.HasPrefix(s, name+"(") && strings.HasSuffix(s, ")") {
		return s[len(name)+1 : len(s)-1], true
	}
	return "", false
}

func validateCondition(cond string) error {
	_, left, right, err := SplitCondition(cond)
	if err != nil {
		return err
	}
	hasPlaceholder := false
	for _, side := range []string{left, right} {
		if arg, ok := CutCall(side, "len"); ok {
			side = arg
		}
		isKnown := strings.HasPrefix(side, "[BODY].") || slices.Contains(Placeholders, side)
		if !isKnown && strings.HasPrefix(side, "[") && strings.HasSuffix(side, "]") {
			return fmt.Errorf("unknown placeholder. Use one of %s", strings.Join(Placeholders, ", "))
		}
		hasPlaceholder = hasPlaceholder || isKnown
	}
	if !hasPlaceholder {
		return fmt.Errorf("no placeholder on either side of the first operator. Use one of %s", strings.Join(Placeholders, ", "))
	}
	if pattern, ok := CutCall(right, "pat"); ok {
		if _, err := path.Match(pattern, ""); err != nil {
			return err
		}
	}
	return nil
}
