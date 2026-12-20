package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/config"
)

// cancelAfterBrowser cancels the run ctx right after the first evaluated
// fetch — simulates Ctrl-C landing mid-collection.
type cancelAfterBrowser struct {
	fakeBrowser
	cancel context.CancelFunc
}

func (b *cancelAfterBrowser) EvaluateJSON(ctx context.Context, expr string) (string, error) {
	out, err := b.fakeBrowser.EvaluateJSON(ctx, expr)
	if b.calls == 1 && b.cancel != nil {
		b.cancel()
	}
	return out, err
}

func TestRunCanceledBeforeStartAborts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &Runner{
		Source:  &config.Source{ID: "t", BaseURL: "https://example.test"},
		Browser: &fakeBrowser{body: `{}`, status: 200},
	}
	res := r.Run(ctx)
	if !errors.Is(res.Err, context.Canceled) {
		t.Fatalf("Run err = %v, want context.Canceled", res.Err)
	}
}

// Ctrl-C mid-collection: collected offers stay as a partial result
// (Complete=false) and the remaining steps are skipped, not churned.
func TestRunCanceledMidCollectionIsPartial(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doc := `{"offers": [{"merchant": "Shop", "reward": "5% back"}]}`
	r := &Runner{
		Source: &config.Source{
			ID:      "t",
			BaseURL: "https://example.test",
			Offers: []config.Step{
				{FetchAPI: &config.FetchAPISpec{
					URL: "/one", Name: "one", SaveAs: "one",
					Extract: &config.Extract{
						Items:  "offers[*]",
						Status: "eligible",
						Fields: map[string]config.FieldMap{
							"merchant":   {Path: "merchant"},
							"rewardText": {Path: "reward"},
						},
					},
				}},
				{FetchAPI: &config.FetchAPISpec{URL: "/two", Name: "two"}},
			},
		},
		Browser: &cancelAfterBrowser{
			fakeBrowser: fakeBrowser{body: doc, status: 200},
			cancel:      cancel,
		},
	}
	res := r.Run(ctx)
	if res.Err != nil {
		t.Fatalf("interrupt is a partial result, not an error: %v", res.Err)
	}
	if res.Complete {
		t.Fatal("interrupted run must not be Complete")
	}
	if len(res.Offers) != 1 {
		t.Fatalf("offers already collected must survive: got %d, want 1", len(res.Offers))
	}
	// Step two must not have been fetched on the dead ctx.
	if got := len(res.SkippedLog); got == 0 {
		t.Fatal("interrupted run must record the skipped reason")
	}
}
