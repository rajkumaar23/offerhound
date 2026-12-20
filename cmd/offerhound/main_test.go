package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/config"
	"github.com/rajkumaar23/offerhound/internal/engine"
	"github.com/rajkumaar23/offerhound/internal/offer"
)

// A Ctrl-C early in the run cancels the shared run ctx. A source that
// completed its collection afterwards must still land on the server:
// pushSource detaches from the run ctx instead of inheriting the cancel.
func TestPushSurvivesCanceledRunCtx(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Ctrl-C already fired before this source's push

	client := engine.NewClient(srv.URL, "tok")
	req := engine.IngestReq{
		User: "default", Source: "examplebank", Worker: "host", Complete: true,
		Note:   "collected 1 offers",
		Offers: []offer.Offer{{ID: "x", Merchant: "Shop", RewardText: "5% back"}},
	}
	if err := pushSource(ctx, client, req); err != nil {
		t.Fatalf("push on canceled run ctx failed: %v", err)
	}
	if !strings.Contains(gotBody, `"examplebank"`) {
		t.Fatalf("server saw unexpected ingest body: %s", gotBody)
	}
}

// Ctrl-C right after the first source completed: that source ran and its
// push landed (syncFn did both), and the walk stops instead of starting the
// next source on a dead ctx.
func TestRunSourcesStopsOnCancelAfterCompletedSource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sources := map[string]*config.Source{
		"a": {ID: "a"}, "b": {ID: "b"}, "c": {ID: "c"},
	}
	var ran []string
	errs := runSources(ctx, []string{"a", "b", "c"}, sources,
		func(c context.Context, b *config.Source, _ string) error {
			ran = append(ran, b.ID)
			if b.ID == "a" {
				cancel() // Ctrl-C arrives after a's collection+push
			}
			return nil
		}, "host")
	if len(ran) != 1 || ran[0] != "a" {
		t.Fatalf("sources run = %v, want only [a]", ran)
	}
	if len(errs) != 1 || !strings.Contains(errs[0], "interrupted; 2 source(s) skipped: b c") {
		t.Fatalf("errs = %v, want one interrupted line naming b and c", errs)
	}
}

// A failing source is recorded but does not stop the walk: the next source
// still syncs and pushes.
func TestRunSourcesContinuesPastSourceErrors(t *testing.T) {
	sources := map[string]*config.Source{"a": {ID: "a"}, "b": {ID: "b"}}
	var ran []string
	errs := runSources(context.Background(), []string{"a", "b"}, sources,
		func(_ context.Context, b *config.Source, _ string) error {
			ran = append(ran, b.ID)
			if b.ID == "a" {
				return context.Canceled
			}
			return nil
		}, "host")
	if len(ran) != 2 {
		t.Fatalf("sources run = %v, want a and b", ran)
	}
	if len(errs) != 1 || errs[0] != "a: context canceled" {
		t.Fatalf("errs = %v, want only a's failure", errs)
	}
}
