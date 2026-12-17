package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rajkumaar23/offerhound/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func post(t *testing.T, url, token, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Offerhound-Token", token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

const ingestBody = `{"user":"amy","source":"c1","complete":true,"offers":[
  {"id":"a","merchant":"Chewy","rewardText":"Up to 7X miles","channel":"Online",
   "status":"eligible","notes":"7X on Autoship only"}]}`

func TestIngestAuthAndSearch(t *testing.T) {
	s := newTestStore(t)
	hs := httptest.NewServer(New(s, "tok123").Handler())
	defer hs.Close()

	// POST without token => 401 (writes are gated)
	if resp := post(t, hs.URL+"/api/ingest", "", ingestBody); resp.StatusCode != 401 {
		t.Fatalf("want 401, got %d", resp.StatusCode)
	}
	resp := post(t, hs.URL+"/api/ingest", "tok123", ingestBody)
	if resp.StatusCode != 200 {
		t.Fatalf("ingest with token: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// GETs are OPEN — no token anywhere below
	resp, _ = http.Get(hs.URL + "/api/search?user=amy&q=autoship")
	var offers []map[string]any
	json.NewDecoder(resp.Body).Decode(&offers)
	resp.Body.Close()
	if len(offers) != 1 || offers[0]["merchant"] != "Chewy" {
		t.Fatalf("notes search over open API: %+v", offers)
	}
	// popup payload must carry the fine print
	if offers[0]["notes"] != "7X on Autoship only" {
		t.Fatalf("notes not served: %+v", offers[0])
	}
	// another wallet sees nothing
	resp, _ = http.Get(hs.URL + "/api/search?user=bob")
	var none []map[string]any
	json.NewDecoder(resp.Body).Decode(&none)
	resp.Body.Close()
	if len(none) != 0 {
		t.Fatalf("wallet leak: %+v", none)
	}

	// UI serves and links assets
	resp, _ = http.Get(hs.URL + "/")
	if resp.StatusCode != 200 || !strings.Contains(mustRead(resp), "offerhound") {
		t.Fatal("index page")
	}
	resp, _ = http.Get(hs.URL + "/assets/app.js")
	if resp.StatusCode != 200 {
		t.Fatal("app.js asset")
	}
}

func TestUsersDropdown(t *testing.T) {
	s := newTestStore(t)
	hs := httptest.NewServer(New(s, "tok123").Handler())
	defer hs.Close()
	post(t, hs.URL+"/api/ingest", "tok123", ingestBody).Body.Close()
	post(t, hs.URL+"/api/ingest", "tok123",
		`{"user":"bob","source":"examplebank","complete":true,"offers":[
		  {"id":"z","merchant":"Target","rewardText":"5%","status":"eligible"}]}`).Body.Close()

	resp, _ := http.Get(hs.URL + "/api/users")
	var users []string
	json.NewDecoder(resp.Body).Decode(&users)
	resp.Body.Close()
	if len(users) != 2 || users[0] != "amy" || users[1] != "bob" {
		t.Fatalf("users dropdown: %v", users)
	}
}

func TestHashOnlyServer(t *testing.T) {
	s := newTestStore(t)
	// server is configured with ONLY the hash — plaintext secret lives on clients
	hs := httptest.NewServer(NewWithHash(s, store.TokenHash("sekrit")).Handler())
	defer hs.Close()
	if resp := post(t, hs.URL+"/api/ingest", "wrong", ingestBody); resp.StatusCode != 401 {
		t.Fatalf("wrong token: %d", resp.StatusCode)
	}
	if resp := post(t, hs.URL+"/api/ingest", "sekrit", ingestBody); resp.StatusCode != 200 {
		t.Fatalf("hashed-token server must accept the plaintext token: %d", resp.StatusCode)
	}
}

func TestHumanPromptNoScreenshots(t *testing.T) {
	s := newTestStore(t)
	hs := httptest.NewServer(New(s, "tok123").Handler())
	defer hs.Close()

	// a sync client asks a human via the server (token-gated write)
	resp := post(t, hs.URL+"/api/human", "tok123",
		`{"user":"amy","source":"c1","prompt":"Enter the SMS code"}`)
	if resp.StatusCode != 200 {
		t.Fatalf("ask: %d", resp.StatusCode)
	}
	var asked struct {
		ID int64 `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&asked)
	resp.Body.Close()
	if asked.ID == 0 {
		t.Fatal("no request id")
	}

	// the waiting client fetches answers — this read carries a code, so it is gated
	req, _ := http.NewRequest("GET", hs.URL+"/api/human/answers?waiting="+itoa(asked.ID), nil)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != 401 {
		t.Fatalf("answer delivery must be token-gated, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// the human on the phone has no token — answer post stays open but is
	// ownership-scoped: wrong user must not resolve someone else's prompt
	if resp := post(t, hs.URL+"/api/human/"+itoa(asked.ID)+"/answer", "",
		`{"answer":"999999","user":"eve"}`); resp.StatusCode != 410 {
		t.Fatalf("foreign-user answer must be refused, got %d", resp.StatusCode)
	}
	if resp := post(t, hs.URL+"/api/human/"+itoa(asked.ID)+"/answer", "",
		`{"answer":"424242","user":"amy"}`); resp.StatusCode != 200 {
		t.Fatalf("open answer post: %d", resp.StatusCode)
	}

	req, _ = http.NewRequest("GET", hs.URL+"/api/human/answers?waiting="+itoa(asked.ID), nil)
	req.Header.Set("X-Offerhound-Token", "tok123")
	resp, _ = http.DefaultClient.Do(req)
	var answers []map[string]any
	json.NewDecoder(resp.Body).Decode(&answers)
	resp.Body.Close()
	if len(answers) != 1 || answers[0]["answer"] != "424242" {
		t.Fatalf("answer delivery: %+v", answers)
	}
}

func itoa(i int64) string { return strings.TrimSpace(jsonNum(i)) }

func jsonNum(i int64) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func mustRead(resp *http.Response) string {
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestWhitespaceHashFailsClosed(t *testing.T) {
	s := newTestStore(t)
	hs := httptest.NewServer(NewWithHash(s, "   ").Handler())
	defer hs.Close()
	// operator handed us whitespace: NOT open mode — writes must 401 even
	// with any plaintext token attempt.
	if resp := post(t, hs.URL+"/api/ingest", "anything",
		`{"user":"bob","source":"b","complete":true,"offers":[{"id":"x","merchant":"M","rewardText":"5%","status":"eligible"}]}`); resp.StatusCode != 401 {
		t.Fatalf("whitespace hash must fail closed, got %d", resp.StatusCode)
	}
}

func TestOversizedBodyRejected(t *testing.T) {
	s := newTestStore(t)
	hs := httptest.NewServer(New(s, "tok123").Handler())
	defer hs.Close()
	resp := post(t, hs.URL+"/api/human/1/answer", "", `{"answer":"`+strings.Repeat("9", 3<<20)+`","user":"amy"}`)
	if resp.StatusCode != 400 {
		t.Fatalf("3MB body must be rejected at the reader, got %d", resp.StatusCode)
	}
}

func TestNoRemoteIconsInjectsConfig(t *testing.T) {
	s := newTestStore(t)
	sv := New(s, "tok123")
	hs := httptest.NewServer(sv.Handler())
	defer hs.Close()
	resp, _ := http.Get(hs.URL + "/")
	body := mustRead(resp)
	if !strings.Contains(body, `"remoteIcons":true`) {
		t.Fatalf("default page must enable icons, got %q", body[:200])
	}
	sv.NoRemoteIcons = true
	resp, _ = http.Get(hs.URL + "/")
	if body = mustRead(resp); !strings.Contains(body, `"remoteIcons":false`) {
		t.Fatal("--no-remote-icons must flip the page config")
	}
}

func TestPWAAssetsServed(t *testing.T) {
	s := newTestStore(t)
	srv := httptest.NewServer(New(s, "").Handler())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/sw.js")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("sw.js: %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/javascript" {
		t.Fatalf("sw.js content-type: %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("sw.js cache-control: %q", cc)
	}
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Contains(body, []byte("oh-shell")) {
		t.Fatal("sw.js body looks wrong")
	}

	resp2, err := http.Get(srv.URL + "/assets/manifest.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		t.Fatalf("manifest: %d", resp2.StatusCode)
	}
	if ct := resp2.Header.Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("manifest content-type: %q", ct)
	}

	resp3, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	home, _ := io.ReadAll(resp3.Body)
	if !bytes.Contains(home, []byte(`rel="manifest"`)) {
		t.Fatal("index.html does not reference the manifest")
	}
}

func TestLogoFetchCacheAndMiss(t *testing.T) {
	s := newTestStore(t)
	srv := httptest.NewServer(New(s, "tok123").Handler())
	defer srv.Close()

	// Fake issuer CDN serving a tiny PNG and counting hits.
	var hits int32
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
	}))
	defer cdn.Close()

	body := `{"user":"amy","source":"c1","complete":true,"offers":[
	  {"id":"a","merchant":"Chewy","imageURL":"` + cdn.URL + `/logo.png"}]}`
	resp := post(t, srv.URL+"/api/ingest", "tok123", body)
	if resp.StatusCode != 200 {
		t.Fatalf("ingest: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// First fetch: cache miss -> download from the issuer -> serve.
	resp, err := http.Get(srv.URL + "/api/logo?vendor=chewy")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("logo: want 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("logo content-type: %q", ct)
	}
	blob, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if len(blob) == 0 {
		t.Fatal("logo body empty")
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("issuer hits after first fetch: %d, want 1", hits)
	}

	// Second fetch: served from cache, issuer not re-hit.
	resp, err = http.Get(srv.URL + "/api/logo?vendor=chewy")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("issuer re-hit on cache hit: %d", hits)
	}

	// Unknown vendor: 404 (no logo source anywhere in the wallet).
	resp, err = http.Get(srv.URL + "/api/logo?vendor=nobody")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("unknown vendor: want 404, got %d", resp.StatusCode)
	}
}
