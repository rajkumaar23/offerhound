/* offerhound UI — no frameworks, desktop-first responsive grid. The server
   is a dumb store: this page only reads. A wallet dropdown switches users. */
const $ = (s) => document.querySelector(s);
const state = {
  q: "", channel: "", source: "", timer: null,
  user: localStorage.getItem("oh-user") || "default",
};

function api(path, params = {}) {
  const qs = new URLSearchParams(params);
  if (state.user) qs.set("user", state.user);
  const sep = path.includes("?") ? "&" : "?";
  return fetch(`${path}${qs.toString() ? sep + qs : ""}`).then((r) => {
    if (!r.ok) throw new Error(r.status + " " + path);
    return r.json();
  });
}

function esc(s) {
  return String(s ?? "").replace(/[&<>"]/g, (c) =>
    ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
}

function safeURL(u) {
  // href injection guard: esc() does not stop javascript:/data: schemes.
  try {
    const x = new URL(u, location.href);
    return x.protocol === "https:" || x.protocol === "http:" ? x.href : "";
  } catch (e) { return ""; }
}

function daysLeft(iso) {
  if (!iso) return null;
  return Math.floor((new Date(iso + "T23:59:59Z") - Date.now()) / 86400000);
}

/* Rule-based description compression (v0.11.0). Issuers pad offers with
   "Earn 15% back on a single purchase, up to a total of $3" — the card face
   only needs "15% back up to $3". Conservative regexes: anything they cannot
   compress safely keeps its full length in the detail sheet. A follow-up
   pass may replace this with AI shortening at ingest time. */
const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

function shortDesc(text) {
  let s = String(text || "").trim();
  if (!s) return "";
  s = s.replace(/^(earn|get|enjoy|save|receive|redeem)\s+/i, "");
  s = s.replace(/\bon a single purchase,?\s*/gi, "");
  s = s.replace(/\bon eligible purchases,?\s*/gi, "");
  s = s.replace(/\bon purchases,?\s*/gi, "");
  s = s.replace(/up to a total of\s+/gi, "up to ");
  s = s.replace(/up to a maximum of\s+/gi, "up to ");
  s = s.replace(/a total of\s+/gi, "");
  s = s.replace(/\sor more\b/gi, "");
  s = s.replace(/(\$\d[\d,]*(?:\.\d+)?)\s+back\b/gi, "$1");
  // Trailing issuer boilerplate ("Terms Apply.", "T&Cs apply", "See terms
  // for details") carries no card-face value — the sheet keeps the full text.
  s = s.replace(/[\s,]*(terms|t&cs)[^.]*\.?\s*$/i, "");
  s = s.replace(/\s+([.,;:])/g, "$1");
  // "…$5 up to $5" — cap equal to the value is pure template noise.
  s = s.replace(/^(\$\d[\d,]*(?:\.\d+)?)\s+up to\s+\1\b/gi, "$1");
  return s.replace(/\s+/g, " ").trim().replace(/[.,;]+\s*$/, "");
}

/* Normalized for "does the description add anything beyond the reward line"
   checks: case/punctuation-insensitive. The reward gets the same "$5 back" →
   "$5" compression first, so "Earn up to $10 back" and "Up to $10 back"
   count as the same statement. */
function normText(s) {
  return String(s || "").toLowerCase().replace(/[^a-z0-9]+/g, "");
}
function normReward(s) {
  return normText(String(s || "").replace(/(\$\d[\d,]*(?:\.\d+)?)\s*back\b/gi, "$1"));
}

/* Expiry chip: always shown when a date exists — days-left for near offers,
   short date beyond ~2 months, muted "expired" for past dates. */
function expiryTag(iso) {
  const dl = daysLeft(iso);
  if (dl === null) return "";
  if (dl < 0) return `<span class="tag expired">expired</span>`;
  if (dl === 0) return `<span class="tag expiring">today</span>`;
  if (dl <= 60) return `<span class="tag${dl <= 7 ? " expiring" : ""}">${dl}d left</span>`;
  const parts = String(iso).split("-").map(Number);
  if (parts.length !== 3 || !MONTHS[parts[1] - 1]) return "";
  return `<span class="tag">by ${MONTHS[parts[1] - 1]} ${parts[2]}</span>`;
}

/* Vendor identity block: the server-cached logo (/api/logo) layered over a
   deterministic monogram, so every card reads as a recognizable vendor even
   when the issuer publishes no logo URL. Monogram color is hashed from the
   merchant name (stable per vendor); a real logo, when present, covers it.
   The logo is fetched from our own server (never a third-party icon CDN) and
   self-removes on 404, revealing the monogram beneath. */
function initials(name) {
  const parts = String(name || "").trim().split(/\s+/).filter(Boolean);
  if (!parts.length) return "?";
  if (parts.length === 1) return parts[0].slice(0, 2).toUpperCase();
  return (parts[0][0] + parts[1][0]).toUpperCase();
}
function monoColor(name) {
  let h = 0;
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0;
  return `hsl(${h % 360} 52% 42%)`;
}
function avatar(m) {
  const name = String(m || "").trim();
  if (!name) return "";
  return `<span class="avatar" style="--mono:${monoColor(name)}">` +
    `<span class="mono">${esc(initials(name))}</span>` +
    `<img class="logo" src="/api/logo?vendor=${encodeURIComponent(name)}" alt="" loading="lazy" onerror="this.remove()">` +
    `</span>`;
}

function groupOffers(offers) {
  // Same merchant+reward on two cards = ONE offer shown on two card chips.
  // Grouping is display-only; underlying rows (per-card status/notes) are
  // kept for the detail sheet.
  const groups = [];
  const idx = new Map();
  for (const o of offers) {
    // sourceId (issuer offer id / store id) keeps same-merchant offers at
    // different locations as separate cards — the multi-card merge below is
    // for ONE offer on several cards, not several offers at one merchant.
    const k = [o.source, o.merchant, o.title, o.rewardText, o.channel, o.sourceId].join("\u0000");
    let g = idx.get(k);
    if (!g) {
      g = { source: o.source, merchant: o.merchant, title: o.title, rewardText: o.rewardText,
            channel: o.channel, origin: o.origin, description: o.description, cards: [] };
      idx.set(k, g);
      groups.push(g);
    }
    g.cards.push(o);
  }
  return groups;
}

async function renderResults() {
  let offers = [];
  try {
    offers = await api("/api/search", {
      q: state.q, channel: state.channel, source: state.source,
      limit: 5000,
    });
  } catch (e) { console.error(e); }
  const groups = groupOffers(offers);
  $("#meta").textContent = offers.length
    ? `${groups.length} offer${groups.length === 1 ? "" : "s"}` +
      (groups.length !== offers.length ? ` (on ${offers.length} card listings)` : "")
    : "";
  if (!groups.length) {
    $("#results").innerHTML = `<div class="empty"><img class="empty-mascot" src="/assets/mascot.png" alt="offerhound">
      No matching offers in this wallet.<br>
      Try a looser term, another wallet, or run a sync from your client.</div>`;
    return;
  }
  $("#results").innerHTML = groups.map((g, i) => {
    const earliest = g.cards.map((c) => c.expiryDate).filter(Boolean).sort()[0];
    // Dead-simple card face (v0.11.0): vendor, merchant, reward, expiry,
    // channel, card names. No added/not-added status — users verify enrolment
    // in the issuer app anyway, so a scraped status is noise here. The
    // description only appears when the compressed form adds something the
    // reward line does not already say.
    const short = shortDesc(g.description);
    const showDesc = short && normText(short) !== normReward(g.rewardText);
    // Card-face reward reads as a title, so compress its boilerplate the same
    // way the description is: "Earn 15% back on a single purchase, up to a
    // total of $3" -> "15% back up to $3". Full text stays in the sheet.
    const reward = shortDesc(g.rewardText) || g.rewardText;
    return `<button class="offer" data-i="${i}">
      <div class="head">${avatar(g.merchant)}<span class="headtext"><span class="merchant">${esc(g.merchant)}</span><span class="reward">${esc(reward)}</span></span></div>
      ${showDesc ? `<div class="sub">${esc(short)}</div>` : ""}
      <div class="cards">${g.cards.map((c) =>
        `<span class="cardchip">${esc(c.cardLabel || "default")}</span>`).join("")}</div>
      <div class="tags">
        ${expiryTag(earliest)}
        ${g.channel ? `<span class="tag">${esc(g.channel)}</span>` : ""}
      </div></button>`;
  }).join("");
  document.querySelectorAll(".offer").forEach((el) =>
    el.addEventListener("click", () => openSheet(groups[+el.dataset.i])));
}

function openSheet(g) {
  const perCard = g.cards.map((c) => {
    const dl = daysLeft(c.expiryDate);
    return `<div class="cardblock">
      <div class="cardblock-head"><span class="cardchip${c.status === "enrolled" ? " added" : ""}">${esc(c.cardLabel || "default")}</span>
        <span class="cardblock-status ${c.status === "enrolled" ? "ok" : ""}">${c.status === "enrolled" ? "added ✓" : "not added"}</span>
        ${c.expiryDate ? `<span class="cardblock-exp">${esc(c.expiryDate)}${dl !== null ? ` (${dl < 0 ? "expired" : dl + "d"})` : ""}</span>` : ""}</div>
      ${c.notes ? `<div class="notes">${esc(c.notes)}</div>` : ""}
    </div>`;
  }).join("");
  $("#sheetBody").innerHTML = `
    <div class="sheet-head">${avatar(g.merchant)}<h2>${esc(g.merchant)} <span style="color:var(--accent-hi)">${esc(shortDesc(g.rewardText) || g.rewardText)}</span></h2></div>
    <div class="sub">${esc(g.source)}${g.channel ? " · " + esc(g.channel) : ""}</div>
    ${g.description ? `<h3>Description</h3><div class="notes">${esc(g.description)}</div>` : ""}
    <h3>On your cards (${g.cards.length})</h3>${perCard}
    ${g.cards.map((c) => c.termsUrl).filter(Boolean).map(safeURL).filter(Boolean).length ? `<h3>Terms</h3><a href="${g.cards.map((c) => c.termsUrl).filter(Boolean).map(safeURL).filter(Boolean)[0]}" target="_blank" rel="noopener">offer terms ↗</a>` : ""}
    ${g.cards.map((c) => c.detailUrl).filter(Boolean).map(safeURL).filter(Boolean).length ? `<h3>At the source</h3><a href="${g.cards.map((c) => c.detailUrl).filter(Boolean).map(safeURL).filter(Boolean)[0]}" target="_blank" rel="noopener">open the issuer's page ↗</a>` : ""}`;
  $("#sheet").classList.remove("hidden");
}

async function renderUsers() {
  let users = [];
  try { users = await fetch("/api/users").then((r) => r.json()); } catch (e) { return; }
  if (!users.length) users = ["default"];
  if (!users.includes(state.user)) state.user = users[0];
  const sel = $("#userSel");
  sel.innerHTML = users.map((u) =>
    `<option ${u === state.user ? "selected" : ""}>${esc(u)}</option>`).join("");
  sel.onchange = () => {
    state.user = sel.value;
    localStorage.setItem("oh-user", state.user);
    renderAll();
  };
}

async function renderSources() {
  let sources = [];
  try { sources = await api("/api/sources"); } catch (e) { return; }
  $("#sources").innerHTML = sources.map((b) =>
    `<span class="bank"><span class="dot ${esc(b.status)}"></span>${esc(b.name)}:
     ${b.lastSync ? esc(shortAgo(b.lastSync)) : "never"}</span>`).join("");
  // Source chips double as the mobile health indicator: each carries the
  // source's sync-status dot (the header strip is phone-hidden — see CSS).
  const chips = ["<button class='chip on' data-source=''><span class='chip-all-full'>All sources</span><span class='chip-all-short'>All</span></button>"]
    .concat(sources.map((b) =>
      `<button class="chip" data-source="${esc(b.key)}"><span class="dot ${esc(b.status)}"></span>${esc(b.name)}</button>`));
  $("#sourceChips").innerHTML = chips.join("");
  syncStickyTop(); // source chips can change header/toolbar height (wrapping)
  // Fade the right edge only when the row genuinely overflows (narrow phones).
  const row = $("#sourceChips");
  row.classList.toggle("scrollable", row.scrollWidth > row.clientWidth + 1);
  document.querySelectorAll("[data-source]").forEach((el) => el.addEventListener("click", () => {
    state.source = el.dataset.source;
    document.querySelectorAll("[data-source]").forEach((x) => x.classList.toggle("on", x === el));
    renderResults();
  }));
}

function shortAgo(iso) {
  const h = (Date.now() - new Date(iso)) / 3600000;
  if (h < 1) return "<1h";
  if (h < 48) return `${Math.round(h)}h`;
  return `${Math.round(h / 24)}d`;
}

/* The sticky toolbar pins at top: var(--header-h). Keep that var equal to the
   REAL header height — it changes with width (source-strip wrapping), font
   loading, and theme — so the toolbar never overlaps or gaps the header. */
function syncStickyTop() {
  const h = document.querySelector("header");
  if (h) document.documentElement.style.setProperty("--header-h", h.offsetHeight + "px");
}
window.addEventListener("resize", syncStickyTop);
if (document.fonts && document.fonts.ready) document.fonts.ready.then(syncStickyTop);

async function pollHuman() {
  try {
    const reqs = await api("/api/human");
    if (reqs.length) {
      const r = reqs[0];
      $("#needsyou").classList.remove("hidden");
      $("#needsyou").innerHTML = `🖐️ <b>${esc(r.source)}</b> needs you: ${esc(r.prompt)}
        <button class="chip" id="openHuman">answer</button>`;
      $("#openHuman").onclick = () => showHuman(r);
    } else {
      $("#needsyou").classList.add("hidden");
      $("#humanSheet").classList.add("hidden");
    }
  } catch (e) { /* transient */ }
}

function showHuman(r) {
  $("#humanPrompt").textContent = r.prompt;
  $("#humanAnswer").value = "";
  $("#humanSheet").classList.remove("hidden");
  $("#humanSend").onclick = async () => {
    const answer = $("#humanAnswer").value.trim();
    if (!answer) return;
    try {
      const res = await fetch(`/api/human/${r.id}/answer`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ answer, user: r.user }),
      });
      if (!res.ok) throw new Error(String(res.status));
      $("#humanSheet").classList.add("hidden");
      pollHuman();
    } catch (e) { alert("already answered? " + e.message); }
  };
}

function renderAll() {
  renderResults();
  renderSources();
  pollHuman();
}

$("#q").addEventListener("input", (e) => {
  clearTimeout(state.timer);
  state.q = e.target.value;
  state.timer = setTimeout(renderResults, 150);
});
document.querySelectorAll("[data-channel]").forEach((el) => el.addEventListener("click", () => {
  state.channel = el.dataset.channel;
  document.querySelectorAll("[data-channel]").forEach((x) => x.classList.toggle("on", x === el));
  renderResults();
}));
$("#sheetClose").onclick = () => $("#sheet").classList.add("hidden");
$("#sheet").onclick = (e) => { if (e.target.id === "sheet") $("#sheet").classList.add("hidden"); };
$("#humanSheet").onclick = (e) => { if (e.target.id === "humanSheet") $("#humanSheet").classList.add("hidden"); };

/* theme toggle — persisted; the head inline script already applied the saved
   theme before first paint, this wires the button + keeps icon/meta in sync. */
function applyTheme(theme) {
  document.documentElement.classList.toggle("light", theme === "light");
  try { localStorage.setItem("oh-theme", theme); } catch (e) {}
  const btn = document.getElementById("themeToggle");
  if (btn) btn.textContent = theme === "light" ? "🌙" : "☀️";
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute("content", theme === "light" ? "#f7f8fa" : "#08090a");
}
(function initTheme() {
  let saved = null;
  try { saved = localStorage.getItem("oh-theme"); } catch (e) {}
  applyTheme(saved === "light" ? "light" : "dark");
  const btn = document.getElementById("themeToggle");
  if (btn) btn.onclick = () =>
    applyTheme(document.documentElement.classList.contains("light") ? "dark" : "light");
})();

renderUsers().then(renderAll);
syncStickyTop();
setInterval(pollHuman, 5000);
setInterval(renderSources, 30000);

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js").catch(() => {});
}
