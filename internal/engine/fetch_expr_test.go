package engine

import (
	"context"
	"strings"
	"testing"
)

// TestFetchExpression pins the generated RequestInit: source pages wrap
// window.fetch (a RUM vendor wraps it on one major issuer portal) and their validation
// throws TypeError on null headers. A rebase once silently reverted the
// "{}"-not-null fix; unit tests saw nothing because the fake ignored the
// expression. This test makes that regression impossible.
func TestFetchExpression(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		url     string
		want    string
		deny    string
	}{
		{"nil headers send empty record", nil, "", "headers: {}", "null"},
		{"empty map sends empty record", map[string]string{}, "", "headers: {}", "null"},
		{"real headers preserved", map[string]string{"Accept": "application/json"}, "",
			`headers: {"Accept":"application/json"}`, "null"},
		{"hostile url is JSON-escaped, never raw", nil, `https://x.test/";alert(1);` + "`" + `${1}` + "`",
			"fetch(\"https://x.test/\\\";alert(1);" + "`" + "${1}" + "`\",", `/";alert(1)`},
		// A "js:" header value is a page-evaluated expression, embedded raw
		// into the fetch init — for tokens the page mints itself (short-lived
		// cardholder JWTs in localStorage).
		{"js: header embeds live expression", map[string]string{"X-Token": "js:localStorage.getItem('T')"}, "",
			`headers: {"X-Token":(localStorage.getItem('T'))}`, "null"},
		{"plain and js headers mix, keys sorted", map[string]string{"Z-Plain": "z", "A-Js": "js:window.T"}, "",
			`headers: {"A-Js":(window.T),"Z-Plain":"z"}`, "null"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fb := &fakeBrowser{body: `[]`, status: 200}
			r := &Runner{Browser: fb}
			u := tc.url
			if u == "" {
				u = "https://example.test/api"
			}
			if _, _, _, err := r.fetch(context.Background(), u, tc.headers); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(fb.lastExpr, tc.want) {
				t.Fatalf("expr missing %q:\n%s", tc.want, fb.lastExpr)
			}
			if strings.Contains(fb.lastExpr, tc.deny) {
				t.Fatalf("expr must never contain %q:\n%s", tc.deny, fb.lastExpr)
			}
		})
	}
}

// TestFetchReqPost pins the POST RequestInit: method + body ride in as
// JSON-marshaled string literals, and a single quote in the body is forced
// to \u0027 (never raw) — the same injection guard the URL gets.
func TestFetchReqPost(t *testing.T) {
	fb := &fakeBrowser{body: `[]`, status: 200}
	r := &Runner{Browser: fb}
	if _, _, _, err := r.fetchReq(context.Background(), "https://x.test/faas",
		map[string]string{"Content-Type": "application/json"}, "POST", `{"k":"X'Y"}`); err != nil {
		t.Fatal(err)
	}
	expr := fb.lastExpr
	for _, want := range []string{`method: "POST"`, `body:`, `credentials: 'include'`} {
		if !strings.Contains(expr, want) {
			t.Fatalf("expr missing %q:\n%s", want, expr)
		}
	}
	if strings.Contains(expr, `X'Y`) {
		t.Fatalf("body single quote left raw:\n%s", expr)
	}
	if !strings.Contains(expr, `X\u0027Y`) {
		t.Fatalf("body single quote not escaped:\n%s", expr)
	}
}
