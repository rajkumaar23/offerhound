package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/config"
)

// Body-offset pagination: the engine re-injects the offset into the JSON
// body per page and stops once pages*BodyStep covers TotalPath's count.
// Mirrors the deals-platform shape (sections[].total + offers[]).
func TestBodyPaginationInjectsOffsetAndStopsAtTotal(t *testing.T) {
	// total=7, step=5: page1 offset 0 (1*5 < 7 -> continue),
	// page2 offset 5 (2*5 >= 7 -> stop). Two fetches, three offers.
	fb := &fakeBrowser{
		status: 200,
		bodies: []string{
			`{"sections":[{"total":7,"offers":[{"merchant":"A","headline":"h1"},{"merchant":"B","headline":"h2"}]}]}`,
			`{"sections":[{"total":7,"offers":[{"merchant":"C","headline":"h3"}]}]}`,
		},
	}
	r := &Runner{
		Source: &config.Source{ID: "t", BaseURL: "https://example.test",
			Offers: []config.Step{{FetchAPI: &config.FetchAPISpec{
				Name:   "catalog",
				URL:    "/api/offers-page",
				Method: "POST",
				Body:   `{"proximity_target":{"latitude":1,"longitude":2},"sections":[{"apply_filter":{},"page_size":5,"sort_by":"relevance"}]}`,
				Paginate: &config.Paginate{
					BodyParam: "page_offset", BodyStep: 5,
					TotalPath: "sections.0.total", MaxPages: 12,
				},
				Extract: &config.Extract{
					Items:  "sections.0.offers[*]",
					Status: "eligible",
					Fields: map[string]config.FieldMap{
						"merchant":   {Path: "merchant"},
						"rewardText": {Path: "headline"},
					},
				},
			}}},
		},
		Browser: fb,
	}
	res := r.Run(context.Background())
	if res.Err != nil {
		t.Fatalf("run: %v", res.Err)
	}
	if !res.Complete {
		t.Fatal("clean paginated run must be Complete")
	}
	if len(res.Offers) != 3 {
		t.Fatalf("offers = %d, want 3", len(res.Offers))
	}
	if fb.calls != 2 {
		t.Fatalf("fetches = %d, want 2 (total covered after page 2)", fb.calls)
	}
	// The offset must ride into the request body as a JSON number,
	// page by page (bodies are embedded as JSON string literals).
	if !strings.Contains(fb.exprs[0], `\"page_offset\":0`) {
		t.Fatalf("page 1 body missing page_offset:0:\n%s", fb.exprs[0])
	}
	if !strings.Contains(fb.exprs[1], `\"page_offset\":5`) {
		t.Fatalf("page 2 body missing page_offset:5:\n%s", fb.exprs[1])
	}
}

// MaxPages is the safety valve when the total never gets covered (e.g. a
// totalPath that stops existing mid-pagination).
func TestBodyPaginationMaxPagesGuard(t *testing.T) {
	// total=100 never covered by 3 pages of 5; each page carries a distinct
	// merchant so the cross-page dedupe can't mask a miscount.
	fb := &fakeBrowser{
		status: 200,
		bodies: []string{
			`{"sections":[{"total":100,"offers":[{"merchant":"A","headline":"h"}]}]}`,
			`{"sections":[{"total":100,"offers":[{"merchant":"B","headline":"h"}]}]}`,
			`{"sections":[{"total":100,"offers":[{"merchant":"C","headline":"h"}]}]}`,
		},
	}
	r := &Runner{
		Source: &config.Source{ID: "t", BaseURL: "https://example.test",
			Offers: []config.Step{{FetchAPI: &config.FetchAPISpec{
				Name:   "catalog",
				URL:    "/api/offers-page",
				Method: "POST",
				Body:   `{"sections":[{"page_size":5}]}`,
				Paginate: &config.Paginate{
					BodyParam: "page_offset", BodyStep: 5,
					TotalPath: "sections.0.total", MaxPages: 3,
				},
				Extract: &config.Extract{
					Items:  "sections.0.offers[*]",
					Status: "eligible",
					Fields: map[string]config.FieldMap{
						"merchant":   {Path: "merchant"},
						"rewardText": {Path: "headline"},
					},
				},
			}}},
		},
		Browser: fb,
	}
	res := r.Run(context.Background())
	if res.Err != nil {
		t.Fatalf("run: %v", res.Err)
	}
	if fb.calls != 3 {
		t.Fatalf("fetches = %d, want 3 (MaxPages cap)", fb.calls)
	}
	if len(res.Offers) != 3 {
		t.Fatalf("offers = %d, want 3", len(res.Offers))
	}
}
