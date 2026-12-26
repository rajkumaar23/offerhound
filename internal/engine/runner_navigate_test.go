package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/rajkumaar23/offerhound/internal/config"
	"gopkg.in/yaml.v3"
)

// navFake records navigations and answers WaitFor from waitErr.
type navFake struct {
	fakeBrowser
	navs    []string
	waitErr error
}

func (f *navFake) Navigate(_ context.Context, u string) error {
	f.navs = append(f.navs, u)
	return nil
}

func (f *navFake) WaitFor(context.Context, string, string, bool, time.Duration) error {
	return f.waitErr
}

func TestNavigateScalarAndGatedForms(t *testing.T) {
	var src config.Source
	srcStr := `
id: examplebank
name: Example Bank
baseUrl: https://offers.example.test
login:
  steps:
    - navigate: https://offers.example.test/start
    - navigate:
        url: https://login.example.test/
        when: { js_path: "document.body", timeout: 5s }
offers:
  - name: x
    fetchApi: /api/offers
    extract: { items: "$[*]" }
`
	if err := yaml.Unmarshal([]byte(srcStr), &src); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := src.Validate(); err != nil {
		t.Fatalf("validate: %v", err)
	}
	st := src.Login.Steps
	if st[0].Navigate.URL != "https://offers.example.test/start" || st[0].Navigate.When != nil {
		t.Fatalf("scalar form mis-parsed: %+v", st[0].Navigate)
	}
	if st[1].Navigate.URL != "https://login.example.test/" || st[1].Navigate.When == nil ||
		st[1].Navigate.When.JSPath != "document.body" || st[1].Navigate.When.Timeout.Dur() != 5*time.Second {
		t.Fatalf("gated form mis-parsed: %+v", st[1].Navigate)
	}
}

func TestNavigateWhenSkipsOnTimeout(t *testing.T) {
	gated := config.Step{Navigate: &config.NavigateSpec{
		URL:  "https://login.example.test/",
		When: &config.WaitSpec{JSPath: "document.body", Timeout: config.Duration(time.Second)},
	}}
	plain := config.Step{Navigate: &config.NavigateSpec{URL: "https://offers.example.test/end"}}

	// Predicate never turns truthy (WaitFor times out) => navigate skipped,
	// remaining steps still run.
	f := &navFake{waitErr: errors.New("timed out")}
	r := &Runner{Browser: f}
	if err := r.runSteps(context.Background(), []config.Step{gated, plain}); err != nil {
		t.Fatalf("gated navigate timeout must be a skip, got %v", err)
	}
	if len(f.navs) != 1 || f.navs[0] != "https://offers.example.test/end" {
		t.Fatalf("gated navigate must have been skipped, navs=%v", f.navs)
	}

	// Predicate turns truthy => navigate happens.
	f2 := &navFake{}
	r2 := &Runner{Browser: f2}
	if err := r2.runSteps(context.Background(), []config.Step{gated}); err != nil {
		t.Fatalf("gated navigate: %v", err)
	}
	if len(f2.navs) != 1 || f2.navs[0] != "https://login.example.test/" {
		t.Fatalf("gated navigate must have run, navs=%v", f2.navs)
	}
}
