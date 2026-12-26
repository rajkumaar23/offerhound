package config

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestNavigateGatedValidation(t *testing.T) {
	mk := func(navYAML string) func() error {
		return func() error {
			var s Step
			if err := yaml.Unmarshal([]byte(navYAML), &s); err != nil {
				return err
			}
			return s.validate()
		}
	}
	if err := mk(`navigate: { when: { js_path: "x", timeout: 5s } }`)(); err == nil {
		t.Fatal("navigate without url must fail validation")
	}
	if err := mk(`navigate: { url: "https://x.test", when: { js_path: "x" } }`)(); err == nil {
		t.Fatal("navigate.when without timeout must fail validation")
	}
	if err := mk(`navigate: { url: "https://x.test", when: { timeout: 5s } }`)(); err == nil {
		t.Fatal("navigate.when without predicate must fail validation")
	}
	if err := mk(`navigate: { url: "https://x.test", when: { js_path: "x", timeout: 5s } }`)(); err != nil {
		t.Fatalf("well-formed gated navigate must validate, got %v", err)
	}
	// Legacy scalar form still validates.
	if err := mk(`navigate: https://x.test/`)(); err != nil {
		t.Fatalf("scalar navigate must validate, got %v", err)
	}
}
