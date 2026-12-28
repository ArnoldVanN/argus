package condition

import (
	"strings"
	"testing"
	"time"

	"github.com/ArnoldVanN/argus/apps/server/internal/config"
)

func TestEvaluate(t *testing.T) {
	ctx := &Context{
		Status:                200,
		ResponseTime:          120 * time.Millisecond,
		Body:                  []byte(`{"status":"UP","data":{"items":[{"name":"a"},{"name":"b"}],"count":2}}`),
		Connected:             true,
		CertificateExpiration: 72 * time.Hour,
	}
	cases := []struct {
		cond string
		want bool
	}{
		{"[STATUS] == 200", true},
		{"[STATUS] != 200", false},
		{"[STATUS] == any(200, 201)", true},
		{"[STATUS] == any(500, 502)", false},
		{"[RESPONSE_TIME] < 500", true},
		{"[RESPONSE_TIME] > 500", false},
		{"[BODY].status == UP", true},
		{"[BODY].data.count >= 2", true},
		{"[BODY].data.items[1].name == b", true},
		{"len([BODY].data.items) == 2", true},
		{"[BODY].missing == ", true},
		{"[BODY] == pat(*\"UP\"*)", true},
		{"[CONNECTED] == true", true},
		{"[CERTIFICATE_EXPIRATION] > 48h", true},
		{"[CERTIFICATE_EXPIRATION] > 96h", false},
		{"[CERTIFICATE_EXPIRATION] > 1d", true},
		{"[CERTIFICATE_EXPIRATION] < 1w", true},
		{"[CERTIFICATE_EXPIRATION] > 7d", false},
	}
	for _, c := range cases {
		got, err := Evaluate(c.cond, ctx)
		if err != nil {
			t.Errorf("%s: %v", c.cond, err)
			continue
		}
		if got != c.want {
			t.Errorf("%s = %v, want %v", c.cond, got, c.want)
		}
	}
}

func TestEvaluateErrors(t *testing.T) {
	ctx := &Context{Body: []byte("not json")}
	for _, cond := range []string{
		"[STATUS]==200",
		"[NOPE] == 1",
		"[BODY].x == 1",
		"[BODY] < 3",
	} {
		if _, err := Evaluate(cond, ctx); err == nil {
			t.Errorf("%s: expected error", cond)
		}
	}
}

func TestDegrades(t *testing.T) {
	for cond, want := range map[string]bool{
		"[RESPONSE_TIME] < 500":         true,
		"500 > [RESPONSE_TIME]":         true,
		"[CERTIFICATE_EXPIRATION] > 7d": true,
		"[STATUS] == 200":               false,
		"[BODY] == [RESPONSE_TIME]s":    false,
		"[RESPONSE_TIME]":               false,
	} {
		if got := Degrades(cond, &Context{CertificateExpiration: -time.Hour}); got != want {
			t.Errorf("Degrades(%q) = %v, want %v", cond, got, want)
		}
	}
	if Degrades("[CERTIFICATE_EXPIRATION] > 7d", &Context{}) {
		t.Error("a check without a certificate is degraded, want failed")
	}
}

func TestDescribe(t *testing.T) {
	ctx := &Context{
		Status:                503,
		ResponseTime:          1234 * time.Millisecond,
		Body:                  []byte("<html>\n  <body>Service Unavailable</body>\n</html>"),
		CertificateExpiration: 100 * time.Hour,
	}
	cases := map[string]string{
		"[STATUS] == 200":                 "[STATUS] (503) == 200",
		"[RESPONSE_TIME] < 500":           "[RESPONSE_TIME] (1.234s) < 500",
		"[CERTIFICATE_EXPIRATION] > 168h": "[CERTIFICATE_EXPIRATION] (100h) > 168h",
		"[BODY] == ok":                    "[BODY] (<html> <body>Service Unavailable</body> </html>) == ok",
		"[BODY].status == UP":             "[BODY].status == UP",
		"no operator":                     "no operator",
	}
	for cond, want := range cases {
		if got := Describe(cond, ctx); got != want {
			t.Errorf("Describe(%q) = %q, want %q", cond, got, want)
		}
	}
}

func TestErrorsHideValues(t *testing.T) {
	for _, cond := range []string{"[BODY] < abc123", "[BODY]==abc123", "[BODY] == pat([abc123)", "[abc123] == 1"} {
		if _, err := Evaluate(cond, &Context{Body: []byte("xyz")}); err == nil || strings.Contains(err.Error(), "abc123") {
			t.Errorf("%s: err = %v, want one without abc123", cond, err)
		}
	}
}

func TestDescribeMasksBeforeCutting(t *testing.T) {
	secret := strings.Repeat("s3cret", 7)
	ctx := &Context{
		Body:   []byte(strings.Repeat("-", 60) + secret),
		Redact: func(s string) string { return strings.ReplaceAll(s, secret, "${secret:TOKEN}") },
	}
	if got, want := Describe("[BODY] == ok", ctx), "[BODY] ("+strings.Repeat("-", 60)+"${secret:TOKEN}) == ok"; got != want {
		t.Errorf("described as %q, want %q", got, want)
	}
	if got, want := Describe("[STATUS] == "+secret, ctx), "[STATUS] (0) == ${secret:TOKEN}"; got != want {
		t.Errorf("described as %q, want %q", got, want)
	}
}

func TestDescribeKeepsJSONReadable(t *testing.T) {
	ctx := &Context{Body: []byte(`{"data": {"k": "a&b<c"}}`)}
	if got, want := Describe("[BODY].data == x", ctx), `[BODY].data ({"k":"a&b<c"}) == x`; got != want {
		t.Errorf("described as %q, want %q", got, want)
	}
}

func TestPlaceholder(t *testing.T) {
	for cond, want := range map[string]string{
		"[STATUS] == 200":               "[STATUS]",
		"[RESPONSE_TIME] < 500":         "[RESPONSE_TIME]",
		"[CERTIFICATE_EXPIRATION] > 7d": "[CERTIFICATE_EXPIRATION]",
		"[BODY].token == hunter2":       "[BODY]",
		"len([BODY].items) > 0":         "[BODY]",
		"200 == [STATUS]":               "[STATUS]",
		"a == b":                        "",
	} {
		if got := Placeholder(cond); got != want {
			t.Errorf("Placeholder(%q) = %q, want %q", cond, got, want)
		}
	}
}

func TestSecrets(t *testing.T) {
	values := map[string]string{"PIN": "1234", "AGE": "10d", "ODD": "a == b, c", "GLOB": `a*[\?`}
	ctx := &Context{
		Body:    []byte(`{"pin": 1234, "wrong": 99, "age": "10d", "odd": "a == b, c", "id": "id-1234", "glob": "xa*[\\?y"}`),
		Secrets: func(s string) string { return config.ReplaceSecretRefs(s, func(n string) string { return values[n] }) },
	}
	for _, tc := range []struct {
		cond      string
		want      bool
		described string
	}{
		{"[BODY].pin == ${secret:PIN}", true, ""},
		{"[BODY].age == ${secret:AGE}", true, ""},
		{"[BODY].odd == ${secret:ODD}", true, ""},
		{"[BODY].id == id-${secret:PIN}", true, ""},
		{"[BODY].id == pat(*-${secret:PIN})", true, ""},
		{"[BODY].odd == any(x, ${secret:ODD})", true, ""},
		{"${secret:PIN} == [BODY].pin", true, ""},
		{`[BODY].age == "${secret:AGE}"`, true, ""},
		{"[BODY].glob == pat(x${secret:GLOB}*)", true, ""},
		{"[BODY].odd == pat(*${secret:GLOB}*)", false, "[BODY].odd == pat(*${secret:GLOB}*)"},
		{"[BODY].pin > ${secret:PIN}", false, "[BODY].pin > ${secret:PIN}"},
		{"[BODY].pin < ${secret:PIN}", false, "[BODY].pin < ${secret:PIN}"},
		{"[BODY].wrong == ${secret:PIN}", false, "[BODY].wrong == ${secret:PIN}"},
		{"[BODY].pin != ${secret:PIN}", false, "[BODY].pin != ${secret:PIN}"},
		{"[BODY].pin != any(1, ${secret:PIN})", false, "[BODY].pin != any(1, ${secret:PIN})"},
		{"${secret:PIN} == [BODY].wrong", false, "${secret:PIN} == [BODY].wrong"},
	} {
		got, err := Evaluate(tc.cond, ctx)
		if err != nil || got != tc.want {
			t.Errorf("%s = %v, %v, want %v", tc.cond, got, err, tc.want)
		}
		if d := Describe(tc.cond, ctx); !tc.want && d != tc.described {
			t.Errorf("Describe(%q) = %q, want %q", tc.cond, d, tc.described)
		}
	}
	for _, cond := range []string{"[BODY].pin < ${secret:AGE}", "[BODY].age == pat([${secret:PIN})", "[BODY].a[x${secret:PIN}] == 1"} {
		if _, err := Evaluate(cond, ctx); err == nil || strings.Contains(err.Error(), "10d") || strings.Contains(err.Error(), "1234") {
			t.Errorf("%s: err = %v, want one without the secret's value", cond, err)
		}
	}
}
