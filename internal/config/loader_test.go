package config

import (
	"strings"
	"testing"
)

const base = `
id: acme
name: Acme Card
baseUrl: https://offers.acme.example
credentials:
  username: env://OH_ACME_USER
  password: env://OH_ACME_PASS
login:
  probe:
    fetchApi: /whoami
    okStatus: [200]
  steps:
    - navigate: https://offers.acme.example/login
    - waitSelector: { selector: "#u", timeout: 10s }
    - fill: { selector: "#u", valueFrom: credential.username }
    - fill: { selector: "#p", valueFrom: credential.password }
    - click: { selector: "button.go", trusted: true }
offers:
  - name: list
    fetchApi: /api/offers
    saveAs: raw
    extract:
      items: "$.data[*]"
      fields:
        merchant: name
        rewardText: reward
`

func TestParseValid(t *testing.T) {
	b, err := Parse([]byte(base), "test.yaml")
	if err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if b.ID != "acme" || len(b.Offers) != 1 || b.Offers[0].FetchAPI == nil {
		t.Fatalf("unexpected parse: %+v", b)
	}
}

func TestClickForbiddenInOffers(t *testing.T) {
	bad := base + "  - click: { selector: \".add\" }\n"
	_, err := Parse([]byte(bad), "bad.yaml")
	if err == nil || !strings.Contains(err.Error(), "read-only rule") {
		t.Fatalf("expected read-only rejection, got %v", err)
	}
}

func TestLiteralCredentialRejected(t *testing.T) {
	bad := strings.Replace(base, "env://OH_ACME_PASS", "hunter2", 1)
	_, err := Parse([]byte(bad), "bad.yaml")
	if err == nil || !strings.Contains(err.Error(), "not a literal") {
		t.Fatalf("expected literal credential rejection, got %v", err)
	}
}

func TestUnknownKeyRejected(t *testing.T) {
	bad := base + "\nextraField: 7\n"
	if _, err := Parse([]byte(bad), "bad.yaml"); err == nil {
		t.Fatal("expected unknown-field error")
	}
}

func TestWaitNeedsTimeout(t *testing.T) {
	bad := strings.Replace(base, "waitSelector: { selector: \"#u\", timeout: 10s }",
		"waitSelector: { selector: \"#u\" }", 1)
	if _, err := Parse([]byte(bad), "bad.yaml"); err == nil {
		t.Fatal("expected timeout-required error")
	}
}

func TestEachFromUnknown(t *testing.T) {
	bad := strings.Replace(base, "saveAs: raw", "saveAs: other", 1) + `
  - name: looped
    each: { from: raw, items: "$[*]", as: a }
    fetchApi: "/x/{{urlquery .a.id}}"
    extract: { items: "$.data[*]", fields: { merchant: m } }
`
	_, err := Parse([]byte(bad), "bad.yaml")
	if err == nil || !strings.Contains(err.Error(), "not saved") {
		t.Fatalf("expected each.from validation, got %v", err)
	}
}

func TestAttachModeRequiresCDP(t *testing.T) {
	bad := strings.Replace(base, "baseUrl: https://offers.acme.example",
		"baseUrl: https://offers.acme.example\nbrowser:\n  mode: attach", 1)
	if _, err := Parse([]byte(bad), "bad.yaml"); err == nil {
		t.Fatal("expected cdpUrl requirement")
	}
}

func TestExamplesDir(t *testing.T) {
	sources, err := LoadDir("../../docs/examples")
	if err != nil {
		t.Fatalf("examples must validate: %v", err)
	}
	if len(sources) < 1 {
		t.Fatalf("expected >=1 example config, got %d", len(sources))
	}
}

// direct: true must survive the stepYAML wire form into FetchAPISpec —
// a silently-dropped flag would flip the step back to in-tab fetch().

// method/body must survive the stepYAML wire form into FetchAPISpec — a
// silently-dropped pair would leave a FaaS POST step issuing a GET.
func TestFetchAPIMethodBodyParse(t *testing.T) {
	y := `
id: acme
name: Acme
baseUrl: https://offers.acme.example
offers:
  - name: faas
    fetchApi: /faas/ReadOffersHubPresentation.web.v1
    method: POST
    body: '{"account_key":"{{urlquery .acct.account_key}}"}'
    saveAs: raw
    extract:
      items: "$.data[*]"
      fields:
        merchant: name
`
	b, err := Parse([]byte(y), "post.yaml")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(b.Offers) != 1 || b.Offers[0].FetchAPI == nil {
		t.Fatalf("unexpected parse: %+v", b)
	}
	f := b.Offers[0].FetchAPI
	if f.Method != "POST" {
		t.Fatalf("method not parsed: %q", f.Method)
	}
	if !strings.Contains(f.Body, "account_key") {
		t.Fatalf("body not parsed: %q", f.Body)
	}
}

// paginate body-offset mode: the wire form must carry every field (a
// silently-dropped bodyParam would flip the step to single-page fetches)
// and the validation rules must reject the malformed combinations.
func TestPaginateBodyMode(t *testing.T) {
	valid := `
id: acme
name: Acme
baseUrl: https://offers.acme.example
offers:
  - name: cat
    fetchApi: /api/offers-page
    method: POST
    body: '{"sections":[{"page_size":5}]}'
    paginate:
      bodyParam: page_offset
      bodyStep: 5
      totalPath: sections.0.total
      maxPages: 12
    extract:
      items: "sections.0.offers[*]"
      fields:
        merchant: name
`
	b, err := Parse([]byte(valid), "body.yaml")
	if err != nil {
		t.Fatalf("valid body-mode config must parse: %v", err)
	}
	p := b.Offers[0].FetchAPI.Paginate
	if p == nil || p.BodyParam != "page_offset" || p.BodyStep != 5 || p.TotalPath != "sections.0.total" || p.MaxPages != 12 {
		t.Fatalf("body-mode paginate fields not preserved: %+v", p)
	}

	invalid := []struct{ name, yaml, want string }{
		{"bodyStep required", `
id: acme
name: Acme
baseUrl: https://offers.acme.example
offers:
  - name: cat
    fetchApi: /x
    paginate: {bodyParam: page_offset, totalPath: sections.0.total}
    extract: {items: "a[*]", fields: {merchant: name}}
`, "bodyStep must be > 0"},
		{"totalPath required", `
id: acme
name: Acme
baseUrl: https://offers.acme.example
offers:
  - name: cat
    fetchApi: /x
    paginate: {bodyParam: page_offset, bodyStep: 5}
    extract: {items: "a[*]", fields: {merchant: name}}
`, "requires totalPath"},
		{"cursor modes mutually exclusive", `
id: acme
name: Acme
baseUrl: https://offers.acme.example
offers:
  - name: cat
    fetchApi: /x
    paginate: {bodyParam: page_offset, bodyStep: 5, totalPath: t, cursorParam: c, cursorPath: p}
    extract: {items: "a[*]", fields: {merchant: name}}
`, "mutually exclusive"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.yaml), "bad.yaml"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error %q, got %v", tc.want, err)
			}
		})
	}
}
