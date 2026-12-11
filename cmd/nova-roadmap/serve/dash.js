// The roadmap page: polls /api/roadmap (the server's cached copy) once a second whatever the round trip, and
// patches the DOM in place, as the sprint dashboard does (nova-sprint modules/dash/page/app.js). Nothing is blanked
// on a failed poll: the page holds the last data and says nothing. A repository's areas are fetched when it is
// opened and again when its commit moves.
"use strict";

var PAGE = document.body.dataset.page, API = "/api/roadmap";
var POLL_MS = 1000, MAX_IN_FLIGHT = 2, FETCH_TIMEOUT_MS = 10000;
var $ = function (id) { return document.getElementById(id); };

// ---------- DOM helpers (app.js's, with every cell quiet: nothing on these pages flashes) ----------
function el(tag, cls, text) {
  var e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
}
function setText(e, s) { s = String(s); if (e._val !== s) { e._val = s; e.textContent = s; } }
function setHTML(e, s) { if (e._val !== s) { e._val = s; e.innerHTML = s; } }
function setClass(e, c) { if (e._cls !== c) { e._cls = c; e.className = c; } }
function setTitle(e, t) { t = t || ""; if (e.title !== t) e.title = t; }
function esc(s) { return String(s).replace(/[&<>"']/g, function (c) { return "&#" + c.charCodeAt(0) + ";"; }); }
function makePill() { var p = el("span", "pill"); p.appendChild(el("span", "dot")); p._t = el("span"); p.appendChild(p._t); return p; }
function setPill(p, text, tone, title) { setText(p._t, text); setClass(p, "pill " + tone); setTitle(p, title || text); }

// Keyed rows between a fixed header and an optional total row; nodes are reused and only moved when out of order.
function syncRows(box, header, keys, build, update, total) {
  if (!box._map) { box._map = new Map(); box.textContent = ""; box.appendChild(header); }
  var map = box._map, seen = new Set(), prev = header;
  keys.forEach(function (k) {
    var r = map.get(k);
    if (!r) { r = build(k); map.set(k, r); }
    update(r, k);
    seen.add(k);
    if (prev.nextSibling !== r.node) box.insertBefore(r.node, prev.nextSibling);
    prev = r.node;
  });
  map.forEach(function (r, k) { if (!seen.has(k)) { r.node.remove(); map.delete(k); } });
  if (total && prev.nextSibling !== total) box.insertBefore(total, prev.nextSibling);
  if (!total) while (prev.nextSibling) prev.nextSibling.remove();
}
function headRow(labels) {
  var h = el("div", "row head");
  labels.forEach(function (l) { h.appendChild(el("div", l[1] || "", l[0])); });
  return h;
}
// a table of cells: one row per key, each cell a div with its classes; cells(r, k) fills them
function table(box, cols, keys, cells, total) {
  if (!box._head) box._head = headRow(cols);
  syncRows(box, box._head, keys, function () {
    var r = { node: el("div", "row"), c: [] };
    cols.forEach(function (col, i) { var c = i === 1 ? el("div") : el("div", col[1] || ""); if (i === 1) { c.pill = makePill(); c.appendChild(c.pill); } r.c.push(c); r.node.appendChild(c); });
    return r;
  }, cells, total);
}

// ---------- formats ----------
function dollars(c) { return "$" + Math.ceil(c / 100).toLocaleString("en-US"); }
function money(c) { return "$" + (Math.floor(c / 100)).toLocaleString("en-US") + "." + String(c % 100).padStart(2, "0"); }
// a length of time as the sprint page writes one: "2d 4h", "3h 5m", "12m", "40s"
function span(ms) {
  var s = Math.max(0, Math.round(ms / 1000)), d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  return d ? d + "d " + h + "h" : h ? h + "h " + m + "m" : m ? m + "m" : s + "s";
}
function when(iso) {
  var t = new Date(iso);
  return isNaN(t) ? "-" : t.toLocaleDateString("en-US", { month: "short", day: "numeric" }) + " " + t.toLocaleTimeString("en-US", { hour: "numeric", minute: "2-digit" });
}
var SP = "<span class=\"sp\"> </span>";
function zoneAbbr(d) {
  try { var p = new Intl.DateTimeFormat("en-US", { timeZoneName: "short" }).formatToParts(d).filter(function (x) { return x.type === "timeZoneName"; })[0]; return p ? p.value : ""; }
  catch (e) { return ""; }
}
// the clock: the time of the data on screen, never the wall clock; digits in a fixed 8ch box, proportional spaces
function setLive(at) {
  var parts = new Intl.DateTimeFormat("en-US", { hour: "numeric", minute: "2-digit", second: "2-digit", hour12: true }).formatToParts(at);
  var get = function (t) { var x = parts.filter(function (q) { return q.type === t; })[0]; return x ? x.value : ""; };
  setHTML($("live-text"), "<span class=\"mono clk\"><span class=\"hms\">" + get("hour") + ":" + get("minute") + ":" + get("second") + "</span>" + SP + get("dayPeriod") + SP + "<span class=\"tz\">" + zoneAbbr(at) + "</span></span>");
}

// ---------- the roadmap page ----------
function pctOf(done, cells) { return cells ? Math.floor(100 * done / cells) : 0; }
function count(n) { return n.toLocaleString("en-US"); }
// the bar: one cell per n roadmap cells, the smallest n of the sprint page's ladder whose cells fit at 4 px or more,
// shared among the states by largest remainder, every state with a cell keeping at least one
var LADDER = [1, 2, 3, 4, 5, 10, 20, 25, 50, 100, 200, 250, 500, 1000];
function renderBar(parts) {
  var box = $("overall"), total = parts.reduce(function (a, p) { return a + p[1]; }, 0);
  var fit = Math.max(1, Math.floor((box.clientWidth + 2) / 6)), per = LADDER.filter(function (k) { return Math.ceil(total / k) <= fit; })[0] || LADDER[LADDER.length - 1];
  var n = Math.max(1, Math.ceil(total / per)), shares = parts.map(function (p) { return total ? p[1] * n / total : 0; });
  var got = shares.map(function (s, i) { return parts[i][1] ? Math.max(1, Math.floor(s)) : 0; }), left = n - got.reduce(function (a, b) { return a + b; }, 0);
  shares.map(function (s, i) { return [s - Math.floor(s), i]; }).sort(function (a, b) { return b[0] - a[0]; }).forEach(function (x) { if (left > 0 && parts[x[1]][1]) { got[x[1]]++; left--; } });
  var classes = [];
  parts.forEach(function (p, i) { for (var k = 0; k < got[i]; k++) classes.push(p[0]); });
  var sig = classes.join(" ") + "/" + n;
  if (box._sig === sig) return;
  box._sig = sig;
  box.style.gridTemplateColumns = "repeat(" + Math.max(1, classes.length) + ", minmax(0, 1fr))";
  box.textContent = "";
  classes.forEach(function (c) { box.appendChild(el("div", "cell " + c)); });
}
var lastBar = null;
var STATUS = { error: ["error", "critical"], complete: ["complete", "done"], empty: ["empty", "neutral"], progress: ["in progress", "active"] };
function repoStatus(r) { return r.error ? "error" : !r.cells ? "empty" : r.done === r.cells ? "complete" : "progress"; }
var openKey = decodeURIComponent(location.hash.slice(1)), shownDetail = "", summary = null;
function renderRoadmap(d) {
  summary = d;
  var rs = d.repos || [], at = Date.parse(d.at), byKey = {};
  rs.forEach(function (r) { byKey[r.key] = r; });
  var orgs = {}, areas = 0, areasDone = 0, done = 0, cells = 0, later = 0, errors = 0, complete = 0, newest = null;
  rs.forEach(function (r) {
    orgs[r.org] = 1; done += r.done; cells += r.cells; later += r.later;
    if (r.error) errors++;
    if (r.cells && r.done === r.cells) complete++;
    r.areas.forEach(function (a) { areas++; if (a.cells && a.done === a.cells) areasDone++; });
    if (r.committed_at && (!newest || Date.parse(r.committed_at) > Date.parse(newest.committed_at))) newest = r;
  });
  setText($("o-count"), Object.keys(orgs).length);
  setText($("repos-n"), count(rs.length)); setText($("repos-sub"), errors ? errors + " not read" : "in " + Object.keys(orgs).length + " org" + (Object.keys(orgs).length === 1 ? "" : "s"));
  setText($("areas-n"), count(areas)); setText($("areas-sub"), areasDone + " complete");
  setText($("done-n"), count(done)); setText($("cells-n"), count(cells));
  setText($("pct"), cells ? pctOf(done, cells) + "%" : "-"); setText($("pct-sub"), complete + " of " + rs.length + " repositories complete");
  setText($("last"), newest ? span(at - Date.parse(newest.committed_at)) : "-"); setText($("last-sub"), newest ? "ago, " + newest.key : "");
  var parts = [["done", done], ["later", later], ["todo", cells - done - later]];
  setHTML($("legend"), parts.map(function (p) { return "<span><i class=\"sw " + p[0] + "\"></i>" + { done: "done", later: "later", todo: "to do" }[p[0]] + " " + count(p[1]) + "</span>"; }).join(""));
  lastBar = parts; renderBar(parts);

  table($("repos"), [["repository"], ["status"], ["areas"], ["done", "num"], ["complete", "num keep"]], rs.map(function (r) { return r.key; }), function (row, k) {
    var r = byKey[k], c = row.c, st = STATUS[repoStatus(r)];
    if (!row.wired) { row.wired = true; c[0].addEventListener("click", function () { toggle(k); }); }
    setText(c[0], r.key); setClass(c[0], "name"); setClass(row.node, "row" + (k === openKey ? " open" : ""));
    setTitle(c[0], "commit " + r.commit + (r.committed_at ? ", " + when(r.committed_at) : "") + "\nclick for its tables");
    setPill(c[1].pill, st[0], st[1], r.error || st[0]);
    setText(c[2], r.error ? r.error : r.areas.map(function (a) { return a.title + " " + pctOf(a.done, a.cells) + "%"; }).join(" · ") || "-");
    setClass(c[2], "cut" + (r.error ? " crit" : "")); setTitle(c[2], r.error || r.areas.map(function (a) { return a.title + ": " + a.done + " of " + a.cells; }).join("\n"));
    setText(c[3], r.done + " / " + r.cells); setClass(c[3], "num" + (r.cells ? "" : " zero"));
    setText(c[4], r.cells ? pctOf(r.done, r.cells) + "%" : "-"); setClass(c[4], "num keep" + (r.cells && r.done === r.cells ? " okc" : ""));
  });
  setText($("repos-head"), complete + " complete · " + (rs.length - complete - errors) + " in progress" + (errors ? " · " + errors + " not read" : ""));
  var o = byKey[openKey];
  if (!o) { if (shownDetail) { $("areas").textContent = ""; shownDetail = ""; } return; }
  if (shownDetail !== o.key + "@" + o.commit) loadDetail(o);
}
function toggle(k) {
  openKey = openKey === k ? "" : k;
  history.replaceState(null, "", openKey ? "#" + encodeURIComponent(openKey) : location.pathname);
  shownDetail = ""; $("areas").textContent = "";
  if (summary) renderRoadmap(summary);
  if (openKey) setTimeout(function () { var a = $("areas"); if (a.firstChild) a.firstChild.scrollIntoView({ behavior: "smooth", block: "start" }); }, 300);
}
function loadDetail(r) {
  shownDetail = r.key + "@" + r.commit;
  fetch("/api/repo?key=" + encodeURIComponent(r.key), { cache: "no-store" }).then(function (x) { if (!x.ok) throw new Error("HTTP " + x.status); return x.json(); })
    .then(function (j) { if (openKey === r.key) renderDetail(j.data); }).catch(function () { shownDetail = ""; });
}
var MARK = { true: "✅", false: "❌" };
function renderDetail(r) {
  var box = $("areas");
  box.textContent = "";
  if (r.error) {
    var p = el("section", "panel area"), h = el("div", "panel-head");
    h.appendChild(el("h2", "", r.key)); h.appendChild(el("span", "muted", "not read")); p.appendChild(h);
    p.appendChild(el("div", "empty", r.error)); box.appendChild(p); addFold(p); return;
  }
  r.areas.forEach(function (a) {
    var p = el("section", "panel area"), h = el("div", "panel-head"), rows = el("div", "rows");
    p.style.setProperty("--cols", a.columns.length);
    h.appendChild(el("h2", "", a.title));
    h.appendChild(el("span", "muted", r.key + " · " + a.done + " of " + a.cells + " ✅"));
    p.appendChild(h);
    rows.appendChild(headRow([["feature"]].concat(a.columns.map(function (c) { return [c, "mark"]; }))));
    a.rows.forEach(function (fr) {
      var row = el("div", "row"), name = el("div", "name");
      name.textContent = fr.Title; if (fr.Later) name.appendChild(el("span", "small", " (later)"));
      row.appendChild(name);
      fr.Marks.forEach(function (m) { row.appendChild(el("div", "mark", MARK[m])); });
      rows.appendChild(row);
    });
    var tot = el("div", "row total");
    tot.appendChild(el("div", "", "complete"));
    a.complete.forEach(function (c) { tot.appendChild(el("div", "mark mono", c + "%")); });
    rows.appendChild(tot);
    var sc = el("div", "scroll"); sc.appendChild(rows); p.appendChild(sc);
    box.appendChild(p); addFold(p);
  });
  fitTables();
}
window.addEventListener("resize", function () { if (lastBar) renderBar(lastBar); });

// ---------- fit: compact tables and the header, by measurement, never a breakpoint ----------
function fitTables() {
  document.querySelectorAll(".panel").forEach(function (panel) {
    if (!panel.querySelector(".row.head")) return;
    panel.classList.remove("compact");
    var over = [].some.call(panel.querySelectorAll(".row"), function (r) {
      if (r.scrollWidth > r.clientWidth + 1) return true;
      return [].some.call(r.children, function (c) {
        if (c.classList.contains("name") || c.classList.contains("cut") || c.classList.contains("links")) return false; // cut text is never a reason
        return c.offsetParent !== null && c.scrollWidth > c.clientWidth + 1;
      });
    });
    if (over) panel.classList.add("compact");
  });
}
function fitMetaChips() {
  var order = [$("wordmark")].concat([].slice.call(document.querySelectorAll(".opt-chip")).reverse()), live = $("live"), logo = $("logo");
  order.forEach(function (c) { c.classList.remove("nofit"); });
  var rem = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
  function overflows() {
    var tr = live.getBoundingClientRect(), lr = logo.getBoundingClientRect(), mid = (lr.top + lr.bottom) / 2, right = lr.right, wrapped = tr.top > mid || tr.bottom < mid;
    order.forEach(function (c) { if (c.offsetParent !== null) { var r = c.getBoundingClientRect(); right = Math.max(right, r.right); if (r.top > mid || r.bottom < mid) wrapped = true; } });
    return wrapped || right + 2 * rem > tr.left;
  }
  for (var k = 0; k < order.length && overflows(); k++) order[k].classList.add("nofit");
}
window.addEventListener("resize", function () { fitTables(); fitMetaChips(); });

// ---------- fold: a chevron on every panel, its state kept per page ----------
function addFold(p) {
  var h = p.querySelector(".panel-head"), id = PAGE + "-fold-" + p.querySelector("h2").textContent.trim().toLowerCase(), b = el("button", "fold");
  b.type = "button"; b.title = "Collapse"; b.setAttribute("aria-label", "Collapse table");
  try { if (localStorage.getItem(id) === "1") p.classList.add("folded"); } catch (e) {}
  b.addEventListener("click", function () { p.classList.toggle("folded"); b.title = p.classList.contains("folded") ? "Expand" : "Collapse"; try { localStorage.setItem(id, p.classList.contains("folded") ? "1" : "0"); } catch (e) {} });
  h.appendChild(b);
}
document.querySelectorAll(".panel").forEach(addFold);

// ---------- the poll ----------
// A fixed 1 s timer that never waits on the round trip; at most two fetches in flight; a fetch that hangs is aborted
// after 10 s. An answer is drawn only when its data is newer than what is on screen. A changed build reloads the
// page and keeps the reader's place.
var shownAt = -Infinity, inFlight = 0, build = null;
function accept(j) {
  if (!j || !j.data) return;
  if (j.build) { if (build == null) build = j.build; else if (build !== j.build) { try { sessionStorage.setItem("dash-scroll", String(window.scrollY)); } catch (e) {} location.reload(); return; } }
  $("err-chip").hidden = !j.data.error; setTitle($("err-chip"), j.data.error);
  var at = Date.parse(j.data.at);
  if (isNaN(at) || at <= shownAt || !j.fetchedAt) return;
  shownAt = at;
  try { renderRoadmap(j.data); } catch (e) { console.error(e); }
  setLive(new Date(Date.parse(j.fetchedAt)));
  fitTables(); fitMetaChips();
}
function poll() {
  if (inFlight >= MAX_IN_FLIGHT) return;
  inFlight++;
  var ctl = typeof AbortController === "function" ? new AbortController() : null, kill = ctl && setTimeout(function () { ctl.abort(); }, FETCH_TIMEOUT_MS);
  fetch(API, { cache: "no-store", signal: ctl ? ctl.signal : undefined }).then(function (r) {
    if (!r.ok) throw new Error("HTTP " + r.status);
    return r.json();
  }).then(accept).catch(function () { /* hold: nothing changes on the page */ }).then(function () { inFlight--; if (kill) clearTimeout(kill); });
}
poll(); setInterval(poll, POLL_MS);
fitMetaChips();
(function () {
  var y = null;
  try { y = sessionStorage.getItem("dash-scroll"); sessionStorage.removeItem("dash-scroll"); } catch (e) {}
  if (y != null) [500, 1500, 3000].forEach(function (ms) { setTimeout(function () { window.scrollTo(0, +y); }, ms); });
})();
