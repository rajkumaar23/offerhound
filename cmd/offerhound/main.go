// Command offerhound aggregates personalized credit-card offers from
// issuer portals you must be logged into — driven by declarative YAML.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/rajkumaar23/offerhound/internal/config"
	"github.com/rajkumaar23/offerhound/internal/engine"
	"github.com/rajkumaar23/offerhound/internal/store"
	"github.com/rajkumaar23/offerhound/internal/web"
	"github.com/spf13/cobra"
)

var (
	flagConfigs string
	flagDB      string
	flagServer  string
	flagToken   string
	flagUser    string
)

func main() {
	root := &cobra.Command{
		Use:   "offerhound",
		Short: "Your cards sniff out their own offers.",
	}
	home, _ := os.UserHomeDir()
	defDir := filepath.Join(home, ".offerhound")
	root.PersistentFlags().StringVar(&flagConfigs, "configs", filepath.Join(defDir, "configs"),
		"directory of source YAML configs")
	root.PersistentFlags().StringVar(&flagDB, "db", filepath.Join(defDir, "offerhound.db"),
		"SQLite database path (local mode)")
	root.PersistentFlags().StringVar(&flagServer, "server", "",
		"serve URL to push results to (split mode; omit for local)")
	root.PersistentFlags().StringVar(&flagToken, "token", "",
		"API token for --server (default: OFFERHOUND_TOKEN env; never echoed in --help)")
	root.PersistentFlags().StringVar(&flagUser, "user", store.DefaultUser,
		"wallet this install populates (multi-user scoping key)")

	root.AddCommand(cmdInit(), cmdVerify(), cmdSync(), cmdServe(), cmdSearch(), cmdDoctor())
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func cmdInit() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "Create the data directory and a serve token",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := os.MkdirAll(flagConfigs, 0o700); err != nil {
				return err
			}
			token, err := store.NewToken()
			if err != nil {
				return err
			}
			tokenPath := filepath.Join(filepath.Dir(flagDB), "token")
			if _, err := os.Stat(tokenPath); os.IsNotExist(err) {
				if err := os.MkdirAll(filepath.Dir(flagDB), 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(tokenPath, []byte(token), 0o600); err != nil {
					return err
				}
			}
			fmt.Printf("data dir:  %s\nconfigs:   %s\ntoken:     %s (also used as --token for workers)\n\n"+
				"Next: drop source YAML files into the configs dir (start from docs/examples/ in the repo)\n",
				filepath.Dir(flagDB), flagConfigs, token)
			return nil
		},
	}
}

func cmdVerify() *cobra.Command {
	return &cobra.Command{
		Use:   "verify [file.yaml|dir ...]",
		Short: "Validate source configs (CI gate for the configs repo)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fail := false
			for _, a := range args {
				info, err := os.Stat(a)
				if err != nil {
					fmt.Printf("FAIL %s: %v\n", a, err)
					fail = true
					continue
				}
				var sources map[string]*config.Source
				if info.IsDir() {
					sources, err = config.LoadDir(a)
				} else {
					b, e := config.Load(a)
					sources = map[string]*config.Source{}
					if b != nil {
						sources[b.ID] = b
					}
					err = e
				}
				if err != nil {
					fmt.Printf("FAIL %s: %v\n", a, err)
					fail = true
					continue
				}
				ids := make([]string, 0, len(sources))
				for id := range sources {
					ids = append(ids, id)
				}
				sort.Strings(ids)
				for _, id := range ids {
					fmt.Printf("ok   %s (%d offer steps)\n", id, len(sources[id].Offers))
				}
			}
			if fail {
				return fmt.Errorf("config validation failed")
			}
			return nil
		},
	}
}

func apiToken() string {
	if flagToken != "" {
		return flagToken
	}
	return os.Getenv("OFFERHOUND_TOKEN") // resolved lazily: never a flag default, never in --help
}

func loadSources() (map[string]*config.Source, error) {
	sources, err := config.LoadDir(flagConfigs)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, fmt.Errorf("no source configs found in %s", flagConfigs)
	}
	return sources, nil
}

// syncSource runs one source and stores/ingests results.
func syncSource(ctx context.Context, b *config.Source, worker string, verbose bool) error {
	st, err := store.Open(flagDB)
	if err != nil {
		return err
	}
	defer st.Close()

	br, err := engine.NewBrowser(b.Browser, b.BaseURL)
	if err != nil {
		return err
	}
	defer br.Close()

	var gate engine.Gate = &engine.StoreGate{Store: st, User: flagUser}
	var client *engine.Client
	if flagServer != "" {
		// Split mode: prompts must relay to the serve instance (the local
		// store has no audience there) — same path the worker uses.
		client = engine.NewClient(flagServer, apiToken())
		gate = &engine.ServerGate{Client: client, User: flagUser}
	}
	// An interactive terminal is the best audience of all: prompt right
	// there instead of parking answers behind a web UI.
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice != 0 {
		gate = engine.StdinGate{}
	}

	r := &engine.Runner{Source: b, Browser: br, Log: os.Stderr, Gate: gate}
	res := r.Run(ctx)

	if res.Err != nil {
		st.SetSourceStatus(flagUser, b.ID, "error", res.Err.Error())
		return res.Err
	}
	note := fmt.Sprintf("collected %d offers", len(res.Offers))
	printSkipped := func() {
		for i, s := range res.SkippedLog {
			if i == 5 {
				fmt.Fprintf(os.Stderr, "   … %d more skipped steps\n", len(res.SkippedLog)-5)
				break
			}
			fmt.Fprintf(os.Stderr, "   ! %s\n", s)
		}
	}
	if err := st.Ingest(flagUser, b.ID, res.Cards, res.Offers, res.Complete, note); err != nil {
		if err == store.ErrPartialRejected {
			fmt.Fprintf(os.Stderr, "[%s] partial collection rejected; last-good data kept\n", b.ID)
			printSkipped()
			return nil
		}
		return err
	}
	if flagServer != "" {
		req := engine.IngestReq{
			User: flagUser, Source: b.ID, Bank: b.ID, Worker: worker, Complete: res.Complete, Note: note,
			Cards: res.Cards, Offers: res.Offers,
		}
		if err := pushSource(ctx, client, req); err != nil {
			return err
		}
	}
	fmt.Printf("%s: %d offers (%d cards)%s\n", b.ID, len(res.Offers), len(res.Cards),
		map[bool]string{true: "", false: " [PARTIAL — stale marked]"}[res.Complete])
	if !res.Complete {
		printSkipped()
	}
	if verbose {
		clip := func(s string, n int) string {
			r := []rune(s)
			if len(r) <= n {
				return s
			}
			return string(r[:n-1]) + "…"
		}
		for _, o := range res.Offers[:min(5, len(res.Offers))] {
			fmt.Printf("   %s | %s | %s | %s\n", clip(o.CardLabel, 34), clip(o.Merchant, 42), clip(o.RewardText, 52), o.Status)
		}
	}
	return nil
}

// pushTimeout bounds the per-source server push. The push context is
// detached from the run ctx so Ctrl-C mid-run can't drop completed work.
const pushTimeout = 60 * time.Second

// pushSource pushes one source's collection to the server on a context
// detached from the run ctx: Ctrl-C cancels the run ctx, and a completed
// collection must still land instead of being dropped by an earlier
// interrupt. Bounded by pushTimeout (the HTTP client caps the POST at 60s
// too).
func pushSource(ctx context.Context, client *engine.Client, req engine.IngestReq) error {
	pushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushTimeout)
	defer cancel()
	if err := client.Ingest(pushCtx, req); err != nil {
		return fmt.Errorf("push to server: %w", err)
	}
	return nil
}

// runSources walks the requested sources in order: sync, push (per source,
// inside syncFn), then the next source. An interrupted ctx (Ctrl-C) stops
// before starting the next source — the one already running has returned
// and pushed. Failing sources are recorded and do not stop the walk.
func runSources(ctx context.Context, ids []string, sources map[string]*config.Source,
	sync func(context.Context, *config.Source, string) error, host string) []string {
	var errs []string
	for i, id := range ids {
		if ctx.Err() != nil {
			rest := ids[i:]
			errs = append(errs, fmt.Sprintf("interrupted; %d source(s) skipped: %s",
				len(rest), strings.Join(rest, " ")))
			break
		}
		b, ok := sources[id]
		if !ok {
			errs = append(errs, fmt.Sprintf("%s: no such source config", id))
			continue
		}
		if err := sync(ctx, b, host); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", id, err))
		}
	}
	return errs
}

func cmdSync() *cobra.Command {
	return &cobra.Command{
		Use:   "sync [source ...]",
		Short: "Run source flows and collect offers",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Fail before a potentially multi-hour fetch when the push is
			// guaranteed to 401: --server mode needs a token (flag or env),
			// and it is only consumed at the very end (client.Ingest).
			if flagServer != "" && apiToken() == "" {
				return fmt.Errorf("--server push needs a token but none is set: " +
					"export OFFERHOUND_TOKEN='<plaintext>' or pass --token; " +
					"checked up front so a long fetch isn't wasted on a certain 401")
			}
			sources, err := loadSources()
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			host, _ := os.Hostname()
			errs := runSources(ctx, argsOr(args, sources), sources,
				func(c context.Context, b *config.Source, host string) error {
					return syncSource(c, b, host, true)
				}, host)
			if len(errs) > 0 {
				return fmt.Errorf("%s", strings.Join(errs, "\n"))
			}
			return nil
		},
	}
}

func cmdServe() *cobra.Command {
	var listen, token, tokenHash string
	var noRemoteIcons bool
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Web UI + API: dumb store + phone-first display",
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := store.Open(flagDB)
			if err != nil {
				return err
			}
			defer st.Close()
			var sv *web.Server
			if tokenHash != "" {
				// hash-only mode: the plaintext token never touches this host
				sv = web.NewWithHash(st, tokenHash)
				fmt.Printf("offerhound serving http://%s\nwrite token: <sha256-hash-configured>\n", listen)
			} else {
				if token == "" {
					tokenPath := filepath.Join(filepath.Dir(flagDB), "token")
					if b, err := os.ReadFile(tokenPath); err == nil {
						token = strings.TrimSpace(string(b))
					}
				}
				if token == "" {
					token, _ = store.NewToken()
				}
				sv = web.New(st, token)
				fmt.Printf("offerhound serving http://%s\nwrite token: %s\n"+
					"(GETs open; POSTs need X-Offerhound-Token. Prefer --token-hash to keep the secret off this host.)\n",
					listen, token)
			}
			sv.NoRemoteIcons = noRemoteIcons
			return sv.Serve(listen)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8090", "host:port (0.0.0.0 exposes the LAN; reads open, writes token-gated)")
	cmd.Flags().StringVar(&token, "token", "", "write token plaintext (default: data dir token file)")
	cmd.Flags().StringVar(&tokenHash, "token-hash", "", "write token as hex SHA-256 (preferred: plaintext never touches this host)")
	cmd.Flags().BoolVar(&noRemoteIcons, "no-remote-icons", false, "suppress third-party merchant-icon CDN (no visitor IP/merchant names leave the LAN)")
	return cmd
}

func cmdSearch() *cobra.Command {
	var source, status, channel string
	var limit int
	cmd := &cobra.Command{
		Use:   "search <query...>",
		Short: "Search collected offers from the terminal",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			st, err := store.Open(flagDB)
			if err != nil {
				return err
			}
			defer st.Close()
			res, err := st.Search(store.Query{
				User: flagUser, Text: strings.Join(args, " "), Source: source, Status: status, Channel: channel, Limit: limit,
			})
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
			fmt.Fprintln(w, "CARD\tMERCHANT\tREWARD\tCHANNEL\tSTATUS\tEXPIRES\tNOTES")
			for _, o := range res {
				notes := ""
				if o.Notes != "" {
					notes = "•"
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
					o.CardLabel, o.Merchant, o.RewardText, o.Channel, o.Status, o.ExpiryDate, notes)
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&source, "source", "", "filter by source id")
	cmd.Flags().StringVar(&status, "status", "", "eligible|enrolled")
	cmd.Flags().StringVar(&channel, "channel", "", "in-store|online")
	cmd.Flags().IntVar(&limit, "limit", 50, "max results")
	return cmd
}

// cmdDoctor validates the environment before trusting it with a sync —
// the difference between "chromium exited 1" and an actual answer.
func cmdDoctor() *cobra.Command {
	var live bool
	var probe string
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Validate this environment (browser binary, display, sandbox, server)",
		RunE: func(_ *cobra.Command, _ []string) error {
			sources, _ := config.LoadDir(flagConfigs)
			var list []config.Source
			for _, b := range sources {
				list = append(list, *b)
			}
			checks := engine.Preflight(engine.PreflightOpts{
				Sources: list, Live: live, HTTPProbe: probe,
			})
			if len(checks) == 0 {
				fmt.Println("✅ environment looks good (no container, chromium found, headless-only sources)")
			}
			for _, c := range checks {
				icon := map[string]string{"ok": "✅", "warn": "⚠️ ", "fail": "❌"}[c.Status]
				fmt.Printf("%s %-16s %s\n", icon, c.Name, c.Detail)
				if c.Hint != "" {
					fmt.Printf("   ↳ %s\n", c.Hint)
				}
			}
			if engine.PreflightFailed(checks) {
				os.Exit(1)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&live, "live", false, "actually launch Chromium, run JS, and tear down")
	cmd.Flags().StringVar(&probe, "probe", "", "URL that must answer 200 (serve healthcheck)")
	return cmd
}

func argsOr(args []string, sources map[string]*config.Source) []string {
	if len(args) > 0 {
		return args
	}
	ids := make([]string, 0, len(sources))
	for id := range sources {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
