package offer

import "time"

// Status of an offer relative to the user's card.
type Status string

const (
	Eligible Status = "eligible" // available to add
	Enrolled Status = "enrolled" // already added to card
)

// Offer is a normalized, source-agnostic card offer.
type Offer struct {
	ID          string    `json:"id"`
	Source      string    `json:"source"`         // source key (issuer / program id)
	Bank        string    `json:"bank,omitempty"` // DEPRECATED alias of Source (one release; old UIs read it)
	CardLabel   string    `json:"cardLabel"`
	Merchant    string    `json:"merchant"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	RewardText  string    `json:"rewardText"`
	RewardValue float64   `json:"rewardValue,omitempty"` // parsed magnitude (10 for "10%", 5 for "$5")
	Channel     string    `json:"channel,omitempty"`     // Online | In-Store | …
	Status      Status    `json:"status"`
	Notes       string    `json:"notes,omitempty"` // fine print: category rates, exclusions
	TermsURL    string    `json:"termsUrl,omitempty"`
	SourceID    string    `json:"sourceId,omitempty"`   // raw issuer id (from extract field "sourceId"); used to build detail URLs
	ExpiryDate  string    `json:"expiryDate,omitempty"` // YYYY-MM-DD
	Origin      string    `json:"origin,omitempty"`     // offer-level origin label within the source (was "source" before the rename)
	DetailURL   string    `json:"detailUrl,omitempty"`
	ImageURL    string    `json:"imageURL,omitempty"` // merchant logo URL captured at scrape; the server downloads + caches it, never hotlinked
	ScrapedAt   time.Time `json:"scrapedAt"`
}

// Card is issuer-account metadata shown as chips in the UI.
type Card struct {
	Label string            `json:"label"`
	Extra map[string]string `json:"extra,omitempty"`
}

// Dedupe collapses offers by ID; enrolled wins over eligible.
func Dedupe(in []Offer) []Offer {
	byID := make(map[string]Offer, len(in))
	order := make([]string, 0, len(in))
	for _, o := range in {
		prev, seen := byID[o.ID]
		if !seen {
			byID[o.ID] = o
			order = append(order, o.ID)
			continue
		}
		if prev.Status != Enrolled && o.Status == Enrolled {
			byID[o.ID] = o
		}
	}
	out := make([]Offer, 0, len(order))
	for _, id := range order {
		out = append(out, byID[id])
	}
	return out
}
