package engine

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/config"
)

func TestFetchDirect(t *testing.T) {
	var gotAuth, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("authorization")
		gotUA = r.Header.Get("user-agent")
		w.Header().Set("content-type", "application/json")
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	r := &Runner{Source: &config.Source{ID: "t"}}
	body, status, _, err := r.fetchDirect(context.Background(), srv.URL+"/x", map[string]string{
		"authorization": "JWT abc",
		"user-agent":    "TestUA/1.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	if status != 200 || body != `{"ok":true}` {
		t.Fatalf("status=%d body=%q", status, body)
	}
	if gotAuth != "JWT abc" {
		t.Errorf("authorization header not passed through: %q", gotAuth)
	}
	if gotUA != "TestUA/1.0" {
		t.Errorf("user-agent header not passed through: %q", gotUA)
	}
}

// Direct mode must work without any Browser at all — the whole point is that
// API-only sources need no tab.
func TestFetchExtractDirectNoBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("authorization") != "JWT abc" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"map_pins":[{"store_name":"Test Store","pin_label":"$5","reward_ids":["abc123"]}]}`))
	}))
	defer srv.Close()

	r := &Runner{
		Source: &config.Source{ID: "t", BaseURL: "https://example.test"},
		Log:    io.Discard,
		// Browser intentionally nil: Direct mode must not touch it.
	}
	f := &config.FetchAPISpec{
		Name:   "t",
		URL:    srv.URL + "/dash",
		Direct: true,
		Headers: map[string]string{
			"authorization": "JWT abc",
			"user-agent":    "TestUA/1.0",
		},
		Extract: &config.Extract{
			Items: "$.map_pins[*]",
			Fields: map[string]config.FieldMap{
				"merchant":   {Path: "store_name"},
				"rewardText": {Path: "pin_label"},
				"channel":    {Const: "In-Store"},
				"sourceId":   {Path: "reward_ids", First: true},
			},
			Status: "eligible",
		},
	}
	res := &Result{Complete: true}
	if err := r.fetchExtract(context.Background(), f, map[string]any{}, newLimiter(config.RateLimit{}), res, map[string][]byte{}); err != nil {
		t.Fatal(err)
	}
	if len(res.Offers) != 1 {
		t.Fatalf("offers=%d want 1", len(res.Offers))
	}
	o := res.Offers[0]
	if o.Merchant != "Test Store" || o.RewardText != "$5" || o.Channel != "In-Store" || o.SourceID != "abc123" {
		t.Errorf("unexpected offer: %+v", o)
	}
	if !strings.Contains(o.RewardText, "$5") {
		t.Errorf("rewardText lost: %+v", o)
	}
}

// A Direct step whose target rejects the credential must fail the step loudly
// (non-2xx => error), never silently produce zero offers.
func TestFetchExtractDirectNon2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		w.Write([]byte(`{"error":"unauthorized"}`))
	}))
	defer srv.Close()

	r := &Runner{Source: &config.Source{ID: "t"}, Log: io.Discard}
	f := &config.FetchAPISpec{
		Name:    "t",
		URL:     srv.URL + "/dash",
		Direct:  true,
		Extract: &config.Extract{Items: "$.map_pins[*]"},
	}
	res := &Result{Complete: true}
	err := r.fetchExtract(context.Background(), f, map[string]any{}, newLimiter(config.RateLimit{}), res, map[string][]byte{})
	if err == nil {
		t.Fatal("expected error on 401, got nil")
	}
}

// A direct-only source needs no Browser at all — Run() with a nil
// Browser must still collect (the path API-only sources take).
func TestRunDirectOnlyNoBrowser(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"map_pins":[{"store_name":"Test Store","pin_label":"$5","reward_ids":["abc"]}]}`))
	}))
	defer srv.Close()
	b := &config.Source{
		ID: "t", Name: "t", BaseURL: srv.URL,
		Offers: []config.Step{{FetchAPI: &config.FetchAPISpec{
			Name: "d", URL: srv.URL + "/dash", Direct: true,
			Extract: &config.Extract{Items: "$.map_pins[*]",
				Fields: map[string]config.FieldMap{"merchant": {Path: "store_name"}}},
		}}},
	}
	if b.NeedsBrowser() {
		t.Fatal("direct-only source should not need a browser")
	}
	r := &Runner{Source: b, Log: io.Discard} // Browser intentionally nil
	res := r.Run(context.Background())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(res.Offers) != 1 || res.Offers[0].Merchant != "Test Store" {
		t.Fatalf("offers: %+v", res.Offers)
	}
}
