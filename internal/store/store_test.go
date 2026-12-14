package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/rajkumaar23/offerhound/internal/offer"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesMissingParentDir(t *testing.T) {
	// fresh Docker volume: ~/.offerhound does not exist yet
	s, err := Open(filepath.Join(t.TempDir(), "nested", "deeper", "offers.db"))
	if err != nil {
		t.Fatalf("serve on a cold volume must not die: %v", err)
	}
	s.Close()
}

func sampleOffers(source string) []offer.Offer {
	return []offer.Offer{
		{ID: "1", Source: source, CardLabel: "Premium Card …1234", Merchant: "Acme Store",
			RewardText: "Up to 5X points", Notes: "5X applies to selected categories; 1X everything else",
			Channel: "Online", Status: offer.Eligible, ScrapedAt: time.Now()},
		{ID: "2", Source: source, CardLabel: "Premium Card …1234", Merchant: "Grocer Mart",
			RewardText: "500 miles", Channel: "In-Store", Status: offer.Enrolled,
			ExpiryDate: "2030-01-01", ScrapedAt: time.Now()},
	}
}

func TestIngestAndSearch(t *testing.T) {
	s := newTestStore(t)
	if err := s.Ingest("amy", "c1", []offer.Card{{Label: "Premium Card …1234"}},
		sampleOffers("c1"), true, "test"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Search(Query{User: "amy", Text: "acme"})
	if err != nil || len(got) != 1 || got[0].Merchant != "Acme Store" {
		t.Fatalf("merchant search: %d %v", len(got), err)
	}
	// notes must be searchable — that's where the category fine print lives
	got, err = s.Search(Query{User: "amy", Text: "categories"})
	if err != nil || len(got) != 1 {
		t.Fatalf("notes search: %d %v", len(got), err)
	}
	got, _ = s.Search(Query{User: "amy", Channel: "in-store"})
	if len(got) != 1 || got[0].Merchant != "Grocer Mart" {
		t.Fatalf("channel filter: %+v", got)
	}
	got, _ = s.Search(Query{User: "amy", Status: "enrolled"})
	if len(got) != 1 {
		t.Fatalf("status filter: %+v", got)
	}
	sources, _ := s.Sources("amy")
	if len(sources) != 1 || sources[0].Status != "ok" || len(sources[0].Cards) != 1 {
		t.Fatalf("source health: %+v", sources[0])
	}
}

func TestWalletIsolation(t *testing.T) {
	s := newTestStore(t)
	s.Ingest("amy", "c1", nil, sampleOffers("c1"), true, "")
	s.Ingest("bob", "c1", nil, []offer.Offer{
		{ID: "9", Source: "c1", Merchant: "Best Buy", RewardText: "$50", Status: offer.Eligible},
	}, true, "")
	if got, _ := s.Search(Query{User: "amy"}); len(got) != 2 {
		t.Fatalf("amy sees %d offers, want her own 2 only", len(got))
	}
	got, _ := s.Search(Query{User: "bob"})
	if len(got) != 1 || got[0].Merchant != "Best Buy" {
		t.Fatalf("bob's wallet contaminated: %+v", got)
	}
	users, _ := s.Users()
	if len(users) != 2 || users[0] != "amy" || users[1] != "bob" {
		t.Fatalf("Users(): %v", users)
	}
	// empty user falls back to the default wallet, never leaks others
	if got, _ := s.Search(Query{}); len(got) != 0 {
		t.Fatalf("default wallet must be empty, got %d", len(got))
	}
}

func TestPartialKeepsStale(t *testing.T) {
	s := newTestStore(t)
	s.Ingest("amy", "c1", nil, sampleOffers("c1"), true, "good")
	// a partial sync touching only one merchant must not drop the other
	if err := s.Ingest("amy", "c1", nil, []offer.Offer{
		{ID: "1", Source: "c1", Merchant: "Acme Store", RewardText: "5X points", Status: offer.Eligible},
	}, false, "partial"); err != nil {
		t.Fatal(err)
	}
	all, _ := s.Search(Query{User: "amy"})
	if len(all) != 2 {
		t.Fatalf("stale offers dropped by partial: %d", len(all))
	}
	for _, o := range all {
		if o.Merchant == "Acme Store" && o.RewardText != "5X points" {
			t.Fatal("partial update not applied")
		}
	}
	sources, _ := s.Sources("amy")
	if len(sources) != 1 || sources[0].Status != "stale" {
		t.Fatalf("source should be marked stale, got %+v", sources)
	}
	// failed full sync after good data => rejected
	err := s.Ingest("amy", "c1", nil, nil, true, "empty full sync")
	if err != ErrPartialRejected {
		t.Fatalf("want ErrPartialRejected, got %v", err)
	}
	all, _ = s.Search(Query{User: "amy"})
	if len(all) != 2 {
		t.Fatal("rejected sync must not touch data")
	}
}

func TestHumanRoundTrip(t *testing.T) {
	s := newTestStore(t)
	id, err := s.AskHuman("amy", "c1", "Enter the SMS code")
	if err != nil || id == 0 {
		t.Fatalf("ask: %d %v", id, err)
	}
	pending, _ := s.PendingHuman("amy")
	if len(pending) != 1 || pending[0].Prompt != "Enter the SMS code" {
		t.Fatalf("pending: %+v", pending)
	}
	if other, _ := s.PendingHuman("bob"); len(other) != 0 {
		t.Fatalf("human prompts must not cross wallets: %+v", other)
	}
	if ok, _ := s.AnswerHuman(id, "eve", "111111"); ok {
		t.Fatal("foreign user must not answer another wallet's prompt")
	}
	ok, err := s.AnswerHuman(id, "amy", "424242")
	if err != nil || !ok {
		t.Fatalf("answer: %v %v", ok, err)
	}
	got, err := s.WaitForAnswer(context.Background(), id, time.Second)
	if err != nil || got != "424242" {
		t.Fatalf("wait: %q %v", got, err)
	}
	if ok, _ := s.AnswerHuman(id, "amy", "000000"); ok {
		t.Fatal("double answer should be rejected")
	}
	answers, _ := s.AnswersFor([]int64{id})
	if len(answers) != 1 || answers[0].Answer != "424242" {
		t.Fatalf("AnswersFor: %+v", answers)
	}
	if pending, _ := s.PendingHuman("amy"); len(pending) != 0 {
		t.Fatalf("answered request still pending: %+v", pending)
	}
}

func TestExpiringSoonSortsFirst(t *testing.T) {
	s := newTestStore(t)
	// Relative dates: hardcoded calendar dates turn this into a time bomb
	// (the original 2026-12-01 "Soon" fixture expired and the test has been
	// red ever since — date('now') legitimately sank it into the expired-last
	// group). day(n) keeps the intent: soonest-future first, expired last.
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	s.Ingest("amy", "c1", nil, []offer.Offer{
		{ID: "a", Source: "c1", Merchant: "Far", RewardText: "x", Status: offer.Eligible,
			ExpiryDate: day(180)},
		{ID: "b", Source: "c1", Merchant: "Soon", RewardText: "y", Status: offer.Eligible,
			ExpiryDate: day(3)},
		{ID: "c", Source: "c1", Merchant: "Gone", RewardText: "z", Status: offer.Eligible,
			ExpiryDate: day(-30)},
	}, true, "")
	all, _ := s.Search(Query{User: "amy"})
	if len(all) != 3 || all[0].Merchant != "Soon" {
		t.Fatalf("expiring-soonest first: %+v", all)
	}
	if all[2].Merchant != "Gone" {
		t.Fatalf("expired last: %+v", all[2])
	}
}

func TestTokenHash(t *testing.T) {
	tok, err := NewToken()
	if err != nil || len(tok) != 48 {
		t.Fatalf("NewToken: %q %v", tok, err)
	}
	hash := TokenHash(tok)
	if !TokenHashMatches(hash, tok) {
		t.Fatal("correct token must match its hash")
	}
	if TokenHashMatches(hash, tok+"x") {
		t.Fatal("wrong token must not match")
	}
	if TokenHashMatches("not-hex", tok) || TokenHashMatches("", tok) {
		t.Fatal("malformed stored hash must never match")
	}
}

// TestMigrateV3ToV4 builds an OLD-schema database (banks table, offers with
// bank+source columns, human_requests with bank) and verifies Open() renames
// everything to the source vocabulary in place, preserving data, and stays
// idempotent across reopens.
func TestMigrateV3ToV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
CREATE TABLE banks (
  user TEXT NOT NULL DEFAULT 'default', key TEXT NOT NULL, name TEXT NOT NULL,
  status TEXT NOT NULL DEFAULT 'never', last_sync TEXT, note TEXT NOT NULL DEFAULT '',
  cards_json TEXT NOT NULL DEFAULT '[]', PRIMARY KEY (user, key));
CREATE TABLE offers (
  user TEXT NOT NULL DEFAULT 'default', id TEXT NOT NULL, bank TEXT NOT NULL,
  card_label TEXT NOT NULL DEFAULT '', merchant TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '', reward_text TEXT NOT NULL DEFAULT '',
  reward_value REAL, channel TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'eligible',
  notes TEXT NOT NULL DEFAULT '', terms_url TEXT NOT NULL DEFAULT '', expiry_date TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '', detail_url TEXT NOT NULL DEFAULT '', scraped_at TEXT NOT NULL,
  PRIMARY KEY (user, bank, id));
CREATE TABLE human_requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT, user TEXT NOT NULL DEFAULT 'default',
  bank TEXT NOT NULL, prompt TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending',
  answer TEXT NOT NULL DEFAULT '', created TEXT NOT NULL, responded TEXT);
INSERT INTO banks(user,key,name) VALUES('default','examplebank','Example Source');
INSERT INTO offers(user,id,bank,card_label,merchant,reward_text,source,scraped_at)
VALUES('default','o1','examplebank','Card','Acme Store','100 points','example-offers','2026-01-01T00:00:00Z');
INSERT INTO human_requests(user,bank,prompt,created) VALUES('default','examplebank','enter OTP','2026-01-01T00:00:00Z');
`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	// schema: sources table, offers source+origin, human_requests source
	for q, want := range map[string]bool{
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='sources'`:     true,
		`SELECT count(*) FROM sqlite_master WHERE type='table' AND name='banks'`:       false,
		`SELECT count(*) FROM pragma_table_info('offers') WHERE name='source'`:         true,
		`SELECT count(*) FROM pragma_table_info('offers') WHERE name='origin'`:         true,
		`SELECT count(*) FROM pragma_table_info('offers') WHERE name='bank'`:           false,
		`SELECT count(*) FROM pragma_table_info('human_requests') WHERE name='source'`: true,
		`SELECT count(*) FROM pragma_table_info('human_requests') WHERE name='bank'`:   false,
	} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n > 0) != want {
			t.Errorf("%s: got %d, want presence=%v", q, n, want)
		}
	}

	// data preserved with renamed columns
	var key, name string
	if err := s.db.QueryRow(`SELECT key,name FROM sources WHERE user='default'`).Scan(&key, &name); err != nil {
		t.Fatal(err)
	}
	if key != "examplebank" || name != "Example Source" {
		t.Errorf("sources row: %q %q", key, name)
	}
	var src, origin, merchant string
	if err := s.db.QueryRow(`SELECT source,origin,merchant FROM offers WHERE id='o1'`).Scan(&src, &origin, &merchant); err != nil {
		t.Fatal(err)
	}
	if src != "examplebank" || origin != "example-offers" || merchant != "Acme Store" {
		t.Errorf("offers row: source=%q origin=%q merchant=%q", src, origin, merchant)
	}
	var hrSrc string
	if err := s.db.QueryRow(`SELECT source FROM human_requests`).Scan(&hrSrc); err != nil {
		t.Fatal(err)
	}
	if hrSrc != "examplebank" {
		t.Errorf("human_requests source: %q", hrSrc)
	}

	// idempotent: reopening must not error or double-apply
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after migration: %v", err)
	}
	s2.Close()
}
