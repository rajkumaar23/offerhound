package engine

import (
	"testing"
	"time"

	"github.com/rajkumaar23/offerhound/internal/config"
)

func TestMapOffers(t *testing.T) {
	doc := []byte(`{"data":[
	  {"merchantDisplayName":"Chewy","buttonText":"7X miles","text":"Online",
	   "subText":"7X on autoship only","offerSources":["affiliate"],"badge":{"text":"7 days left"}},
	  {"merchantDisplayName":"","buttonText":"broken"},
	  {"merchantDisplayName":"Target","buttonText":"Spend $20,\n earn 500 miles","text":"In-Store & Online"}
	]}`)
	ex := &config.Extract{
		Items:  "$.data[*]",
		Status: "eligible",
		Fields: map[string]config.FieldMap{
			"merchant":   {Path: "merchantDisplayName"},
			"rewardText": {Path: "buttonText"},
			"channel":    {Path: "text"},
			"notes":      {Path: "subText"},
			"origin":     {Path: "offerSources", First: true},
			"expiryDate": {Path: "badge.text", Transform: "daysLeftToDate"},
		},
	}
	offers, err := MapOffers("c1", "Venture …1234", doc, ex, time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) != 2 {
		t.Fatalf("malformed item should be skipped, got %d", len(offers))
	}
	o := offers[0]
	if o.Merchant != "Chewy" || o.RewardText != "7X miles" || o.RewardValue != 7 {
		t.Fatalf("bad mapping: %+v", o)
	}
	if o.Notes != "7X on autoship only" || o.Origin != "affiliate" {
		t.Fatalf("notes/origin mapping: %+v", o)
	}
	if o.Status != "eligible" || o.CardLabel != "Venture …1234" {
		t.Fatalf("status/card: %+v", o)
	}
	if _, err := time.Parse("2006-01-02", o.ExpiryDate); err != nil {
		t.Fatalf("daysLeftToDate produced %q", o.ExpiryDate)
	}
	if offers[1].RewardText != "Spend $20, earn 500 miles" {
		t.Fatalf("newlines not collapsed: %q", offers[1].RewardText)
	}
	if offers[0].ID != OfferID(offers[0]) {
		t.Fatal("id not stable")
	}
}

func TestParseRewardValue(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want float64
	}{
		{"7X miles", 7}, {"Up to 14X miles", 14}, {"$5 back", 5},
		{"Spend $20, earn 500 miles", 20}, {"10% back", 10}, {"", 0},
	} {
		if got := parseRewardValue(tc.in); got != tc.want {
			t.Errorf("parseRewardValue(%q)=%v want %v", tc.in, got, tc.want)
		}
	}
}

func TestRenderTemplate(t *testing.T) {
	out, err := renderTemplate("/feed/{{urlquery .acct.id}}?v={{uuid}}", map[string]any{
		"acct": map[string]any{"id": "aB/+="},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "/feed/aB%2F%2B%3D"; len(out) < len(want) || out[:len(want)] != want {
		t.Fatalf("got %q", out)
	}
}

func TestGetArrObjectWildcard(t *testing.T) {
	doc := []byte(`{"modules":{"pl":{"TOK1":{"account_key":"A"},"TOK2":{"account_key":"B"}}}}`)
	got := getArr(doc, "modules.pl.*")
	if !got.IsArray() || len(got.Array()) != 2 {
		t.Fatalf("object wildcard must yield values array, got %s", got.Raw)
	}
	if got.Array()[0].Get("account_key").Str == "" {
		t.Fatalf("wildcard values lost their fields: %s", got.Raw)
	}
	// arrays still resolve normally, and a scalar parent stays non-array
	if a := getArr(doc, "modules.pl.TOK1"); a.IsArray() {
		t.Fatal("object without .* must stay non-array")
	}
	arr := []byte(`{"d":{"l":[1,2]}}`)
	if a := getArr(arr, "d.l"); !a.IsArray() || len(a.Array()) != 2 {
		t.Fatalf("plain array path broken: %s", a.Raw)
	}
}

func TestMapOffersChaseTransforms(t *testing.T) {
	doc := []byte(`{"customerOffers":[{"offers":[
	  {"offerIdentifier":"FIGG:1","offerStatusName":"SERVED",
	   "merchantDetails":{"merchantName":"Calvin Klein"},
	   "offerDetails":{"offerEndTimestamp":"2027-01-01T04:59:59Z",
	     "offerOptions":[{"offerRewardTypeCode":"PERCENTAGE","offerAmount":15.0}]},
	   "offerDisplayDetails":{"rewardDescriptionText":"Earn 15% cash back.<br><br>Brand blurb."}},
	  {"offerIdentifier":"FIGG:2","offerStatusName":"NEW",
	   "merchantDetails":{"merchantName":"Viator"},
	   "offerDetails":{"offerEndTimestamp":"2027-01-12T05:00:00Z",
	     "offerOptions":[{"offerRewardTypeCode":"DOLLAR","offerAmount":10.0}]},
	   "offerDisplayDetails":{"rewardDescriptionText":"Earn $10."}}
	]}]}`)
	ex := &config.Extract{
		Items:  "customerOffers.0.offers[*]",
		Status: "eligible",
		Fields: map[string]config.FieldMap{
			"merchant":   {Path: "merchantDetails.merchantName"},
			"rewardText": {Path: "offerDetails.offerOptions", Transform: "rewardSummary"},
			"notes":      {Path: "offerDisplayDetails.rewardDescriptionText", Transform: "stripHtml"},
			"expiryDate": {Path: "offerDetails.offerEndTimestamp", Transform: "isoToDate"},
			"sourceId":   {Path: "offerIdentifier"},
		},
	}
	offers, err := MapOffers("chase", "Prime Visa …9293", doc, ex, time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) != 2 {
		t.Fatalf("want 2 offers, got %d", len(offers))
	}
	o0 := offers[0]
	if o0.RewardText != "15% cash back" || o0.ExpiryDate != "2027-01-01" ||
		o0.Notes != "Earn 15% cash back. Brand blurb." || o0.SourceID != "FIGG:1" {
		t.Fatalf("bad chase mapping: %+v", o0)
	}
	o1 := offers[1]
	if o1.RewardText != "$10 cash back" || o1.ExpiryDate != "2027-01-12" {
		t.Fatalf("bad chase mapping: %+v", o1)
	}
}

// TestMapOffersFieldTemplate pins the field-level template escape hatch: a
// Chase logo URL derived from the merchant id embedded in offerIdentifier
// (CDLX:<id>:<id>-c). This is the exact template chase.yaml ships.
func TestMapOffersFieldTemplate(t *testing.T) {
	doc := []byte(`{"customerOffers":[{"offers":[
	  {"offerIdentifier":"CDLX:1000413372:1000413372-c",
	   "merchantDetails":{"merchantName":"Fred Meyer"}}
	]}]}`)
	ex := &config.Extract{
		Items: "customerOffers.0.offers[*]",
		Fields: map[string]config.FieldMap{
			"merchant": {Path: "merchantDetails.merchantName"},
			"imageURL": {Template: `https://chaseoffers.chase.com/offerimages/nonannotatedLogo/{{(index (split .offerIdentifier ":") 1)}}.jpg`},
		},
	}
	offers, err := MapOffers("chase", "Prime Visa …9293", doc, ex, time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(offers) != 1 {
		t.Fatalf("want 1 offer, got %d", len(offers))
	}
	want := "https://chaseoffers.chase.com/offerimages/nonannotatedLogo/1000413372.jpg"
	if offers[0].ImageURL != want {
		t.Fatalf("ImageURL = %q, want %q", offers[0].ImageURL, want)
	}
}
