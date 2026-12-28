package config

import (
	"strings"
	"testing"
)

func TestValidateCondition(t *testing.T) {
	for cond, valid := range map[string]bool{
		"[STATUS] == 200":                 true,
		"[STATUS] == any(200, 204)":       true,
		"[CERTIFICATE_EXPIRATION] > 14d":  true,
		"len([BODY].items) > 0":           true,
		"[BODY].items[0] == a":            true,
		"[BODY] == pat(SSH-2.0-*)":        true,
		"[BODY].id == pat(${secret:ID}*)": true,
		"[BODY].token == ${secret:TOKEN}": true,
		"200 == [STATUS]":                 true,
		"500 > [RESPONSE_TIME]":           true,
		"[BODY].msg == a < b":             true,
		"a < b == [BODY].msg":             false,
		"a != b == [BODY].msg":            false,
		"STATUS == 200":                   false,
		"[STATUS]==200":                   false,
		"[STATUS] = 200":                  false,
		"[STATU] == 200":                  false,
		"len([BODI]) > 0":                 false,
		"[BODY] == pat([a)":               false,
		"[BODY] == pat(abc[)":             false,
	} {
		if err := validateCondition(cond); (err == nil) != valid {
			t.Errorf("%s: err = %v, want valid %v", cond, err, valid)
		}
	}
}

func TestConditionErrorHidesValue(t *testing.T) {
	t.Setenv("TOKEN", "hunter2")
	_, err := Parse([]byte(`endpoints: [{ key: web, url: "http://x", conditions: ["[STATUS] == 200", "[BODY].token = ${TOKEN}"] }]`))
	if err == nil || !strings.Contains(err.Error(), "conditions[1]") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v, want one for conditions[1] without the value", err)
	}
}

func TestSplitCondition(t *testing.T) {
	for cond, want := range map[string][3]string{
		"[STATUS] == 200":        {"==", "[STATUS]", "200"},
		"[BODY].msg != a == b":   {"!=", "[BODY].msg", "a == b"},
		"[BODY].msg == a != b":   {"==", "[BODY].msg", "a != b"},
		"[BODY].msg == a < b":    {"==", "[BODY].msg", "a < b"},
		"[RESPONSE_TIME] <= 500": {"<=", "[RESPONSE_TIME]", "500"},
	} {
		op, left, right, err := SplitCondition(cond)
		if got := [3]string{op, left, right}; err != nil || got != want {
			t.Errorf("%q split into %q, %v, want %q", cond, got, err, want)
		}
	}
}
