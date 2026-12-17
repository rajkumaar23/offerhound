// Package web serves the offerhound UI (single page, phone-first) and the
// JSON API.
//
// The server is deliberately dumb: it stores what clients push and renders
// it. No scheduler, no job queue, no run bookkeeping — clients (cron,
// manual `offerhound sync`, CI) decide when to send data.
//
// Auth model:
//   - GETs are OPEN by design. Collected card offers mirror public
//     marketing data; the `user` selector is a scoping key, not a secret.
//     The only read exception is answer delivery for human prompts, which
//     carries OTP codes and is token-gated.
//   - POSTs require X-Offerhound-Token whose SHA-256 hash matches the
//     configured hash (constant-time compare). Clients hold the plaintext
//     token; the server can run on only the hash (--token-hash) so a
//     server-side leak never exposes the token.
//   - No screenshots or page artifacts ever pass through this layer.
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/rajkumaar23/offerhound/internal/engine"
	"github.com/rajkumaar23/offerhound/internal/offer"
	"github.com/rajkumaar23/offerhound/internal/store"
)

var sourceIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

//go:embed templates/* assets/*
var static embed.FS

// Server hosts the UI + API over a Store.
type Server struct {
	Store     *store.Store
	tokenHash string // hex SHA-256; empty => writes open (single-user LAN)
	// NoRemoteIcons suppresses third-party CDN assets (merchant icons):
	// the browser then never reveals visitor IPs or merchant names to
	// external hosts.
	NoRemoteIcons bool
}

// New builds a server from a plaintext token (hashed immediately; the
// plaintext is not retained).
func New(s *store.Store, token string) *Server {
	hash := ""
	if token != "" {
		hash = store.TokenHash(token)
	}
	return &Server{Store: s, tokenHash: hash}
}

// NewWithHash builds a server from a pre-computed hex SHA-256 token hash,
// so the plaintext token never touches the server's config or memory.
// A non-empty-but-whitespace hash is operator error, not open mode: fail
// closed so writes can never slip through unauthenticated.
func NewWithHash(s *store.Store, tokenHash string) *Server {
	trimmed := strings.TrimSpace(tokenHash)
	if trimmed == "" && tokenHash != "" {
		trimmed = "invalid-whitespace-input" // matches no token, ever
	}
	return &Server{Store: s, tokenHash: trimmed}
}

// Handler returns the routed handler (usable in httptest).
func (sv *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// reads: open (offer data is not private info)
	mux.HandleFunc("GET /{$}", sv.pageIndex)
	mux.HandleFunc("GET /favicon.ico", sv.serveMascot)
	mux.HandleFunc("GET /assets/{name}", sv.serveAsset)
	mux.HandleFunc("GET /sw.js", sv.serveSW) // root scope for the service worker
	mux.HandleFunc("GET /api/users", sv.apiUsers)
	mux.HandleFunc("GET /api/search", sv.apiSearch)
	mux.HandleFunc("GET /api/sources", sv.apiSources)
	mux.HandleFunc("GET /api/banks", sv.apiSources) // DEPRECATED alias (one release)
	mux.HandleFunc("GET /api/human", sv.apiHumanPending)
	mux.HandleFunc("GET /api/logo", sv.apiLogo)
	// reads that carry secrets: token-gated
	mux.HandleFunc("GET /api/human/answers", sv.authWrite(sv.apiHumanAnswers))
	// writes: token-gated — EXCEPT the human answer post (see below)
	mux.HandleFunc("POST /api/ingest", sv.authWrite(sv.apiIngest))
	mux.HandleFunc("POST /api/human", sv.authWrite(sv.apiAskHuman))
	mux.HandleFunc("POST /api/source/status", sv.authWrite(sv.apiSourceStatus))
	mux.HandleFunc("POST /api/bank/status", sv.authWrite(sv.apiSourceStatus)) // DEPRECATED alias (one release)
	mux.HandleFunc("POST /api/human/{id}/answer", sv.apiHumanAnswer)          // the human has no token
	return mux
}

// --- auth ----------------------------------------------------------------

func (sv *Server) authWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sv.tokenHash != "" && !store.TokenHashMatches(sv.tokenHash, r.Header.Get("X-Offerhound-Token")) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// --- pages -----------------------------------------------------------------

func (sv *Server) pageIndex(w http.ResponseWriter, r *http.Request) {
	tpl, err := static.ReadFile("templates/index.html")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if sv.NoRemoteIcons {
		tpl = bytes.Replace(tpl, []byte(`"remoteIcons":true`), []byte(`"remoteIcons":false`), 1)
	}
	w.Write(tpl)
}

func (sv *Server) serveMascot(w http.ResponseWriter, r *http.Request) {
	b, err := static.ReadFile("assets/mascot.png")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Write(b)
}

// serveSW serves the service worker at the ROOT path so its scope covers
// the whole app. no-cache: browsers must see a changed sw.js to update.
func (sv *Server) serveSW(w http.ResponseWriter, r *http.Request) {
	b, err := static.ReadFile("assets/sw.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/javascript")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}

func (sv *Server) serveAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	b, err := static.ReadFile("assets/" + name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(name, ".css") {
		w.Header().Set("Content-Type", "text/css")
	} else if strings.HasSuffix(name, ".js") {
		w.Header().Set("Content-Type", "text/javascript")
	} else if strings.HasSuffix(name, ".webmanifest") {
		w.Header().Set("Content-Type", "application/manifest+json")
	}
	w.Write(b)
}

// --- api -------------------------------------------------------------------

func jsonOut(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	// Bound every JSON body: unauthenticated endpoints must not let a
	// client make the server allocate freely.
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func (sv *Server) apiUsers(w http.ResponseWriter, r *http.Request) {
	users, err := sv.Store.Users()
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if users == nil {
		users = []string{}
	}
	jsonOut(w, users)
}

func (sv *Server) apiSearch(w http.ResponseWriter, r *http.Request) {
	qs := r.URL.Query()
	// "bank" is the deprecated parameter name (one release of compat).
	source := qs.Get("source")
	if source == "" {
		source = qs.Get("bank")
	}
	res, err := sv.Store.Search(store.Query{
		User:    qs.Get("user"),
		Text:    qs.Get("q"),
		Source:  source,
		Status:  qs.Get("status"),
		Channel: qs.Get("channel"),
		Limit:   atoiDefault(qs.Get("limit"), 200),
	})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if res == nil {
		res = []offer.Offer{}
	}
	// DEPRECATED alias for one release: old UIs read o.bank for grouping.
	for i := range res {
		res[i].Bank = res[i].Source
	}
	jsonOut(w, res)
}

func (sv *Server) apiSources(w http.ResponseWriter, r *http.Request) {
	rows, err := sv.Store.Sources(r.URL.Query().Get("user"))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if rows == nil {
		rows = []store.SourceRow{}
	}
	jsonOut(w, rows)
}

// apiIngest is THE write path: a client pushes everything it collected for
// one (user, source) whenever it feels like it.
func (sv *Server) apiIngest(w http.ResponseWriter, r *http.Request) {
	var req engine.IngestReq
	if !decode(w, r, &req) {
		return
	}
	// "bank" is the deprecated field name (one release of compat: old
	// workers send only bank, new servers prefer source).
	source := req.Source
	if source == "" {
		source = req.Bank
	}
	if source == "" || !sourceIDRe.MatchString(source) {
		http.Error(w, "bad source id", http.StatusBadRequest)
		return
	}
	if err := sv.Store.EnsureSource(req.User, source, source); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	err := sv.Store.Ingest(req.User, source, req.Cards, req.Offers, req.Complete, req.Note)
	if errors.Is(err, store.ErrPartialRejected) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	jsonOut(w, map[string]any{"ok": true, "ingested": len(req.Offers)})
}

// apiSourceStatus lets a client report outcomes (needs_you / error) next to
// a source without ingesting data.
func (sv *Server) apiSourceStatus(w http.ResponseWriter, r *http.Request) {
	var body struct {
		User, Source, Bank, Status, Note string
	}
	if !decode(w, r, &body) {
		return
	}
	// "bank" is the deprecated field name (one release of compat).
	source := body.Source
	if source == "" {
		source = body.Bank
	}
	if !sourceIDRe.MatchString(source) || body.Status == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := sv.Store.SetSourceStatus(body.User, source, body.Status, body.Note); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	jsonOut(w, map[string]any{"ok": true})
}

// apiAskHuman stores only the config-authored prompt string. Screenshots
// are deliberately not accepted: source pages can show names, partial
// account numbers or balances, and no PII belongs in this database.
func (sv *Server) apiAskHuman(w http.ResponseWriter, r *http.Request) {
	var body struct {
		User   string `json:"user"`
		Source string `json:"source"`
		Prompt string `json:"prompt"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !sourceIDRe.MatchString(body.Source) || strings.TrimSpace(body.Prompt) == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	id, err := sv.Store.AskHuman(body.User, body.Source, body.Prompt)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	jsonOut(w, map[string]any{"id": id})
}

// apiHumanPending feeds the UI's needs-you banner (open).
func (sv *Server) apiHumanPending(w http.ResponseWriter, r *http.Request) {
	rows, err := sv.Store.PendingHuman(r.URL.Query().Get("user"))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if rows == nil {
		rows = []store.HumanRequest{}
	}
	jsonOut(w, rows)
}

// apiHumanAnswers delivers OTP answers to the waiting client. Token-gated:
// answers are codes, not marketing data.
func (sv *Server) apiHumanAnswers(w http.ResponseWriter, r *http.Request) {
	var ids []int64
	for _, s := range r.URL.Query()["waiting"] {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	answers, err := sv.Store.AnswersFor(ids)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if answers == nil {
		answers = []store.Answer{}
	}
	jsonOut(w, answers)
}

// apiHumanAnswer is the one "write" the human on the phone makes — the
// human has no token, so this stays open (answer values are OTP codes the
// human already possesses; worst abuse is burning a pending prompt).
func (sv *Server) apiHumanAnswer(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var body struct {
		Answer string `json:"answer"`
		User   string `json:"user"`
	}
	if !decode(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.User) == "" {
		http.Error(w, `{"error":"user required"}`, http.StatusBadRequest)
		return
	}
	ok, err := sv.Store.AnswerHuman(id, body.User, body.Answer)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if !ok {
		http.Error(w, "not found or already resolved", http.StatusGone)
		return
	}
	jsonOut(w, map[string]any{"ok": true})
}

// apiLogo serves a merchant logo cached in the store. On a cache miss it
// downloads the offer's image_url (an issuer-provided CDN URL) exactly once,
// stores it, and serves it from then on — so the browser never contacts a
// third-party icon host and repeat views cost nothing.
func (sv *Server) apiLogo(w http.ResponseWriter, r *http.Request) {
	vendor := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("vendor")))
	if vendor == "" || len(vendor) > 120 {
		http.NotFound(w, r)
		return
	}
	contentType, data, ok, err := sv.Store.GetLogo(vendor)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	if !ok {
		imageURL, err := sv.Store.ImageURLForVendor(vendor)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		if imageURL == "" {
			http.NotFound(w, r) // no logo source for this vendor
			return
		}
		ct, blob, dlErr := downloadLogo(imageURL)
		if dlErr != nil {
			http.NotFound(w, r) // fetch failed; don't cache a failure
			return
		}
		contentType, data = ct, blob
		_ = sv.Store.SaveLogo(vendor, contentType, data) // best-effort; still serve the bytes
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=604800") // logos are stable
	w.Write(data)
}

// downloadLogo fetches a vendor logo over http(s) with a timeout and a hard
// size bound. The URL comes from issuer offer data (trusted), but we still
// reject non-image bodies and cap the read so a hostile or oversized response
// cannot exhaust server memory.
func downloadLogo(rawURL string) (contentType string, data []byte, err error) {
	if !strings.HasPrefix(rawURL, "http://") && !strings.HasPrefix(rawURL, "https://") {
		return "", nil, errors.New("unsupported URL scheme")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(rawURL)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("logo fetch status %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "image/") {
		return "", nil, errors.New("response is not an image")
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, 2<<20)) // 2 MB cap
	if err != nil {
		return "", nil, err
	}
	return ct, data, nil
}

func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(s); err == nil && n > 0 {
		return n
	}
	return def
}

// Serve is a convenience blocking server.
func (sv *Server) Serve(listen string) error {
	srv := &http.Server{
		Addr:              listen,
		Handler:           sv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}
