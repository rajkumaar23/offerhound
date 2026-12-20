// Package engine executes source DSL flows against a real browser over CDP.
package engine

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/remote"
	"github.com/rajkumaar23/offerhound/internal/config"
)

// Browser abstracts the driver so flows can be unit tested against fakes.
type Browser interface {
	Navigate(ctx context.Context, url string) error
	// EvaluateJSON evaluates an async JS expression, awaiting the promise
	// and returning the JSON-stringified result.
	EvaluateJSON(ctx context.Context, expr string) (string, error)
	WaitFor(ctx context.Context, sel, jsPath string, mustExist bool, timeout time.Duration) error
	Click(ctx context.Context, sel, jsPath string, trusted bool, timeout time.Duration) error
	Fill(ctx context.Context, sel, jsPath, value string) error
	CurrentURL(ctx context.Context) (string, error)
	Close()
}

// NewBrowser builds a Browser for the source's config: either launches a
// dedicated Chrome (headless/headful, persistent profile) or attaches to an
// already-running one via its CDP URL.
func NewBrowser(b config.BrowserConfig, baseURL string) (Browser, error) {
	switch b.Mode {
	case "attach":
		return attach(b)
	case "", "launch":
		return launch(b)
	default:
		return nil, fmt.Errorf("unknown browser mode %q", b.Mode)
	}
}

func attach(b config.BrowserConfig) (Browser, error) {
	alloc, allocCancel := remote.NewAllocator(context.Background(), b.CDPURL)
	return &cdpBrowser{alloc: alloc, allocCancel: allocCancel}, nil
}

func launch(b config.BrowserConfig) (Browser, error) {
	headless := b.Headless == nil || *b.Headless
	profile := b.ProfileDir
	if profile == "" {
		home, _ := os.UserHomeDir()
		profile = filepath.Join(home, ".offerhound", "profiles", "default")
	}
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, fmt.Errorf("profile dir: %w", err)
	}
	opts := append(chromedp.DefaultExecAllocatorOptions[:0],
		chromedp.UserDataDir(profile),
		chromedp.Flag("no-default-browser-check", true),
		chromedp.Flag("no-first-run", true),
	)
	// Container escape hatches: CHROME_BIN pins the binary,
	// OFFERHOUND_BROWSER_FLAGS appends extra Chromium flags
	// (comma-separated, e.g. "--no-sandbox,--disable-dev-shm-usage" —
	// the official Docker image ships with these two set).
	if bin := os.Getenv("CHROME_BIN"); bin != "" {
		if _, err := os.Stat(bin); err != nil {
			return nil, fmt.Errorf("CHROME_BIN=%s is not readable: %w", bin, err)
		}
		opts = append(opts, chromedp.ExecPath(bin))
	}
	for name, value := range extraFlagsFromEnv() {
		opts = append(opts, chromedp.Flag(name, value))
	}
	if !headless {
		if _, noDisplay := displayMissing(); noDisplay {
			return nil, fmt.Errorf("headful browser requested but no X display: " +
				"set DISPLAY, run under xvfb-run (common in Docker/CI), set headless: true, " +
				"or use mode: attach — run `offerhound doctor` for a full environment check")
		}
		opts = append(opts, chromedp.Flag("headless", false))
	} else {
		// new headless keeps the closest fingerprint to a real browser
		opts = append(opts, chromedp.Flag("headless", "new"))
	}
	if b.UserAgent != "" {
		opts = append(opts, chromedp.UserAgent(b.UserAgent))
	}
	alloc, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	return &cdpBrowser{alloc: alloc, allocCancel: allocCancel}, nil
}

type cdpBrowser struct {
	alloc       context.Context
	allocCancel context.CancelFunc
	cancel      context.CancelFunc
	tab         context.Context
	tabOnce     bool
}

func (b *cdpBrowser) ensureTab(ctx context.Context) error {
	if b.tabOnce {
		return nil
	}
	b.tab, b.cancel = chromedp.NewContext(b.alloc)
	b.tabOnce = true
	// Hide navigator.webdriver before any page script runs. Chrome 159+
	// rejects --disable-blink-features=AutomationControlled with a visible
	// "not supported" error, so the flag alone no longer hides automation;
	// the per-document JS override works on every version. (firefly-bridge
	// runs the same override — its copy is a no-op bug: it builds the
	// ActionFunc and drops it; execute via cdp.Call like the engine's
	// other cdproto commands.)
	if _, err := chromedp.Run(b.tab, chromedp.Func(func(actx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(actx, t, page.AddScriptToEvaluateOnNewDocument,
			page.AddScriptToEvaluateOnNewDocumentParams{
				Source: "Object.defineProperty(navigator, 'webdriver', { get: () => false, });",
			})
		return err
	})); err != nil {
		return err
	}
	return nil
}

func (b *cdpBrowser) Navigate(ctx context.Context, url string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.ensureTab(ctx); err != nil {
		return err
	}
	return chromedp.Do(b.tab, chromedp.Navigate(url), chromedp.WaitReady("body"))
}

func (b *cdpBrowser) EvaluateJSON(ctx context.Context, expr string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := b.ensureTab(ctx); err != nil {
		return "", err
	}
	out, err := chromedp.Run(b.tab, chromedp.Evaluate[string](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		return "", err
	}
	return out, nil
}

func (b *cdpBrowser) WaitFor(ctx context.Context, sel, jsPath string, mustExist bool, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.ensureTab(ctx); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(b.tab, timeout)
	defer cancel()
	if jsPath != "" {
		if mustExist {
			return chromedp.Do(cctx, chromedp.WaitVisible(chromedp.JSPath(jsPath)))
		}
		return chromedp.Do(cctx, chromedp.WaitNotPresent(chromedp.JSPath(jsPath)))
	}
	if mustExist {
		return chromedp.Do(cctx, chromedp.WaitVisible(sel))
	}
	return chromedp.Do(cctx, chromedp.WaitNotPresent(sel))
}

func (b *cdpBrowser) Click(ctx context.Context, sel, jsPath string, trusted bool, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.ensureTab(ctx); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(b.tab, timeout+5*time.Second)
	defer cancel()
	humanPause(250, 600) // a beat before any click — machine-timed clicks
	// read as automation to behavioral bot filters.
	if !trusted {
		// native .click() via JS — cheap and sufficient for most buttons
		expr := fmt.Sprintf(`(() => { const el = %s; if (!el) return 'missing';
			el.click(); return 'ok'; })()`, targetJS(sel, jsPath))
		_, err := b.EvaluateJSON(cctx, expr)
		return err
	}
	// Trusted path: chromedp.Click dispatches real Input-domain mouse
	// events (unlike JS el.click()), which popup blockers accept.
	if jsPath != "" {
		js := chromedp.JSPath(jsPath)
		return chromedp.Do(cctx,
			chromedp.WaitVisible(js),
			chromedp.Click(js))
	}
	css := chromedp.CSS(sel)
	return chromedp.Do(cctx,
		chromedp.WaitVisible(css),
		chromedp.Click(css))
}

func (b *cdpBrowser) Fill(ctx context.Context, sel, jsPath, value string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.ensureTab(ctx); err != nil {
		return err
	}
	if jsPath == "" {
		// Real form field: type like a person. Instant .value= writes are a
		// classic bot tell (behavioral bot filters challenge fills that
		// land too fast), so
		// focus + clear via JS, then per-rune CDP insertText with jittered
		// pauses. Missing element stays a silent no-op (flows rely on it).
		return b.typeInto(ctx, sel, value)
	}
	// Native-setter write + input/change events: React/Angular-compatible.
	expr := fmt.Sprintf(`(() => {
		const el = %s;
		if (!el) return 'missing';
		const setter = Object.getOwnPropertyDescriptor(
			el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype,
			'value').set;
		setter.call(el, %s);
		el.dispatchEvent(new Event('input', {bubbles: true}));
		el.dispatchEvent(new Event('change', {bubbles: true}));
		return 'ok';
	})()`, targetJS(sel, jsPath), quote(value))
	_, err := b.EvaluateJSON(ctx, expr)
	return err
}

// typeInto focuses an existing input and types value char-by-char with
// human-ish delays. Returns nil (no-op) when the element is absent — login
// flows rely on that for their already-signed-in branch. When the element IS
// present, the typed value is verified to have stuck: a field that silently
// stays empty is how a form gets submitted blank (observed on the capitalone
// sign-in 2026-12-16 — both fields read "This field is required" after the
// flow reported success). One retry, then a loud error.
func (b *cdpBrowser) typeInto(ctx context.Context, sel, value string) error {
	for attempt := range 2 {
		if attempt > 0 {
			humanPause(400, 900) // let the page settle before the fallback path
		}
		var state string
		var err error
		if attempt == 0 {
			state, err = b.typeOnce(ctx, sel, value) // per-rune insertText: human-like
		} else {
			// Fallback: native-setter + events — the mechanism the engine
			// used before 2026-11-26 (8603419), proven on the portals in
			// use, and immune to browsers that ACCEPT Input.insertText but
			// discard its text (worker system Chrome, 2026-12-16: focus
			// intact, field empty, insertText error-free both attempts).
			state, err = b.setterFill(ctx, sel, value)
		}
		if err != nil {
			return err
		}
		if state == "missing" {
			return nil // element absent: legitimate no-op
		}
		if state == "typed" && b.valueStuck(ctx, sel) {
			return nil
		}
		if attempt == 1 {
			return fmt.Errorf("fill verification failed after per-rune AND setter attempts (%s)", b.fieldDiag(ctx, sel))
		}
	}
	return nil // unreachable: every path above returns
}

// setterFill writes the value via the native value-setter + input/change
// events — pure DOM JS, no Input-domain dependency. This is the jsPath
// fill mechanism and the pre-2026-11-26 selector-fill mechanism.
func (b *cdpBrowser) setterFill(ctx context.Context, sel, value string) (string, error) {
	expr := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return 'missing';
		const setter = Object.getOwnPropertyDescriptor(
			el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype,
			'value').set;
		setter.call(el, %s);
		el.dispatchEvent(new Event('input', {bubbles: true}));
		el.dispatchEvent(new Event('change', {bubbles: true}));
		return 'ok';
	})()`, quote(sel), quote(value))
	res, err := b.EvaluateJSON(ctx, expr)
	if err != nil {
		return "", err
	}
	if res != "ok" { // raw string — see typeOnce's note on EvaluateJSON
		return res, nil // "missing"
	}
	return "typed", nil
}

// typeOnce performs one focus+clear+type attempt. Returns "missing" when the
// element is absent, "unfocused" when focus could not be held, "typed" after
// the full value was inserted.
func (b *cdpBrowser) typeOnce(ctx context.Context, sel, value string) (string, error) {
	// "Read the page" BEFORE touching the field: a pause AFTER focusing hands
	// the page a window to move focus, and Input.insertText then lands in
	// whatever holds focus (or nowhere) — the capitalone sign-in failure of
	// 2026-12-16 typed twice into a provably-focused field that stayed empty.
	humanPause(350, 800)
	focus := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return 'missing';
		el.scrollIntoView({block: 'center'});
		el.focus();
		if (document.activeElement !== el) return 'unfocused';
		const setter = Object.getOwnPropertyDescriptor(
			el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype,
			'value').set;
		setter.call(el, '');
		el.dispatchEvent(new Event('input', {bubbles: true}));
		return 'ok';
	})()`, quote(sel))
	res, err := b.EvaluateJSON(ctx, focus)
	// Type ONLY when focus is provably ours: Input.insertText lands in
	// whatever element holds focus, so a stale selector must never type a
	// password into the username box. Anything but 'ok' is the caller's call
	// (no-op or retry), never typed-into.
	if err != nil {
		return "", err
	}
	// NOTE: EvaluateJSON returns RAW strings — chromedp's Evaluate[string]
	// json.Unmarshals the CDP result, quotes stripped — so compare against
	// raw "ok". The quoted `"ok"` form used from v0.9.2 on never matched:
	// typing was skipped entirely and the "did not stick" errors were the
	// comparison failing, not the field staying empty.
	if res != "ok" {
		return res, nil // "missing" / "unfocused"
	}
	// Real key events, element-targeted — chromedp.SendKeys (Input key
	// events), the mechanism firefly-bridge has typed bank credentials
	// through on this same worker for months. It re-focuses the element per
	// key (no stale-focus drift), and at jittered pace reads as human typing
	// to behavioral filters — instant .value= writes are the bot tell.
	// (Input.insertText, the 2026-11-26 choice, was silently discarded by
	// Chrome 159 headful: accepted, no error, text nowhere.)
	for _, r := range value {
		if err := chromedp.Do(b.tab, chromedp.SendKeys(sel, string(r))); err != nil {
			return "", err
		}
		humanPause(45, 140)
	}
	_, _ = b.EvaluateJSON(ctx, fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return 'ok';
		el.dispatchEvent(new Event('input', {bubbles: true}));
		el.dispatchEvent(new Event('change', {bubbles: true}));
		return 'ok';
	})()`, quote(sel)))
	return "typed", nil
}

// valueStuck reports whether the field actually holds a value after typing.
// Polled over a short window, not read once: an Angular-style re-render can
// detach the node or momentarily empty it right after the input event, and a
// single read then false-negatives a value that is present milliseconds
// later (capitalone 2026-12-16: the field diag said value=nonempty AFTER the
// instant check said empty — the setter HAD landed). Non-emptiness is the
// check — page-side formatting transforms (case, masks) must not false-fail
// it; the observed failure mode was a wholly empty field.
func (b *cdpBrowser) valueStuck(ctx context.Context, sel string) bool {
	for range 10 { // ~2s max; the re-render case resolves in <500ms
		res, err := b.EvaluateJSON(ctx, fmt.Sprintf(`(() => {
			const el = document.querySelector(%s);
			if (!el) return 'gone';
			return el.value !== '' ? 'stuck' : 'empty';
		})()`, quote(sel)))
		if err == nil && res == "stuck" { // raw string — see typeOnce's note
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
	return false
}

// fieldDiag describes a field's state for error messages — shape only, never
// credential content: readOnly/disabled, empty-vs-nonempty, where focus sits,
// and whether some OTHER input picked up the text (focus bounced mid-type).
func (b *cdpBrowser) fieldDiag(ctx context.Context, sel string) string {
	res, err := b.EvaluateJSON(ctx, fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return 'element gone';
		const ae = document.activeElement;
		// checkbox/radio .value is a fixed attribute ('on'), never typed
		// text — scanning them false-flagged the Remember-Me box (capitalone
		// omni-checkbox-1, 2026-12-16). Text-ish types only.
		const others = [...document.querySelectorAll('input')]
			.filter(i => i !== el && i.value !== '' &&
				['text', 'password', 'email', 'search', 'tel', 'url', 'number'].includes(i.type))
			.map(i => i.id || i.name || i.type);
		return 'readOnly=' + el.readOnly + ' disabled=' + el.disabled +
			' value=' + (el.value === '' ? 'empty' : 'nonempty') +
			' activeElement=' + (ae ? (ae.id || ae.tagName) : 'none') +
			' textLandedIn=' + (others.length ? others.join(',') : 'nowhere');
	})()`, quote(sel)))
	if err != nil || res == "" {
		return "diag unavailable"
	}
	return res // raw string — nothing to unquote
}

// humanPause sleeps a random span to break up machine-timed interactions.
func humanPause(minMs, maxMs int64) {
	d := minMs
	if maxMs > minMs {
		d += rand.Int63n(maxMs - minMs)
	}
	time.Sleep(time.Duration(d) * time.Millisecond)
}

func (b *cdpBrowser) CurrentURL(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := b.ensureTab(ctx); err != nil {
		return "", err
	}
	return chromedp.Run(b.tab, chromedp.Location())
}

func (b *cdpBrowser) Close() {
	if b.cancel != nil {
		b.cancel()
	}
	if b.allocCancel != nil {
		b.allocCancel()
	}
}

func targetJS(sel, jsPath string) string {
	if jsPath != "" {
		return "(" + jsPath + ")"
	}
	return "document.querySelector(" + quote(sel) + ")"
}

func quote(s string) string {
	return "`" + esc(s) + "`"
}

func esc(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch r {
		case '`', '\\', '$':
			out = append(out, '\\', r)
		case '\n':
			out = append(out, '\\', 'n')
		default:
			out = append(out, r)
		}
	}
	return string(out)
}
