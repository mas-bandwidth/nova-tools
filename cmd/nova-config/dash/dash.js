// The fleet and index pages: each polls its /api answer (the server's cached copy) once a second whatever the
// round trip, and patches the DOM in place, as the sprint dashboard does (nova-sprint modules/dash/page/app.js).
// Nothing is blanked on a failed poll: the page holds the last data and says nothing.
"use strict";

var PAGE = document.body.dataset.page, API = PAGE === "fleet" ? "/api/fleet" : "/api/services";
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

// ---------- the fleet page ----------
var ONLINE = { online: ["online", "good"], offline: ["offline", "critical"] };
var HEALTH = { ok: "okc", fail: "crit", unreachable: "crit" };
function peerTitle(m, o) { return o ? m.name + " " + o[0] + " on the tailnet" + (m.last_seen ? ", last seen " + m.last_seen : "") : "unknown: no fresh peers file names it"; }
function onlineRank(s) { return s === "online" ? 0 : s === "offline" ? 2 : 1; }
function renderFleet(d) {
  var at = Date.parse(d.at), ms = d.machines || [], rented = d.rented || [], mg = d.managed || [];
  var all = ms.concat(mg), on = all.filter(function (m) { return m.online === "online"; }), off = all.filter(function (m) { return m.online === "offline"; });
  var probed = all.some(function (m) { return m.online; });
  var runners = ms.reduce(function (a, m) { return a + m.runners; }, 0), withRunners = ms.filter(function (m) { return m.runners > 0; }).length;
  setText($("m-count"), all.length); setText($("r-count"), runners);
  setText($("online"), probed ? on.length : "-"); setText($("online-of"), all.length);
  var peersStale = d.peers_at && at - Date.parse(d.peers_at) > 120000;
  setText($("online-sub"), !probed ? (!d.peers_at ? "unknown: no peers file" : peersStale ? "unknown: the peers file is stale" : "unknown: no tailnet peer matched") : off.length ? off.length + " offline: " + off.map(function (m) { return m.name; }).join(", ") : "every machine is on the tailnet");
  setText($("runners"), runners); setText($("runners-sub"), "on " + withRunners + " machine" + (withRunners === 1 ? "" : "s"));
  var checked = ms.filter(function (m) { return m.health; }), healthy = checked.filter(function (m) { return m.health === "ok"; });
  setText($("healthy"), d.health_at ? healthy.length : "-"); setText($("healthy-of"), checked.length);
  setClass($("healthy").parentNode, "big" + (d.health_at && healthy.length < checked.length ? " warning" : ""));
  setText($("health-sub"), d.health_at ? "last run " + span(at - Date.parse(d.health_at)) + " ago" : "no health run saved");
  var overdue = rented.filter(function (r) { return r.return_by && Date.parse(r.return_by) < at; }).length;
  setHTML($("rate"), esc(money(d.rate_cents)) + "<small>/ hour</small>");
  setText($("rate-sub"), rented.length + " box" + (rented.length === 1 ? "" : "es") + (overdue ? " · " + overdue + " overdue" : ""));
  setClass($("rate"), "big" + (overdue ? " critical" : ""));
  var pct = d.ceiling_cents ? d.month_cents * 100 / d.ceiling_cents : 0;
  setText($("month"), (d.month_complete ? "" : "≥ ") + dollars(d.month_cents));
  setClass($("month"), "big" + (pct >= 100 ? " critical" : pct >= 80 ? " warning" : ""));
  setText($("month-sub"), d.ceiling_cents ? Math.round(pct) + "% of " + dollars(d.ceiling_cents) + " this month" : "rented boxes this month");

  ms.sort(function (a, b) { return onlineRank(a.online) - onlineRank(b.online) || a.name.localeCompare(b.name); });
  var byName = {}; ms.forEach(function (m) { byName[m.name] = m; });
  table($("machines"), [["machine"], ["status"], ["os"], ["cores", "num"], ["roles"], ["runners"], ["health", "keep"], ["disk", "num"]], ms.map(function (m) { return m.name; }), function (r, k) {
    var m = byName[k], c = r.c, o = ONLINE[m.online];
    setText(c[0], m.name); setClass(c[0], "name");
    setPill(c[1].pill, o ? o[0] : "-", o ? o[1] : "neutral", peerTitle(m, o));
    setText(c[2], (m.os + " " + m.arch).trim() || "-"); setClass(c[2], "cut" + (m.os ? "" : " zero"));
    setText(c[3], m.cores || "-"); setClass(c[3], "num" + (m.cores ? "" : " zero"));
    setText(c[4], m.roles || "-"); setClass(c[4], "cut" + (m.roles ? "" : " zero"));
    setHTML(c[5], m.runners ? "<span class=\"mono\">" + m.runners + "</span>" + (m.scopes ? "<span class=\"small\"> · " + esc(m.scopes) + "</span>" : "") : "-");
    setClass(c[5], "cut" + (m.runners ? "" : " zero")); setTitle(c[5], m.scopes_full);
    var age = d.health_at ? " · " + span(at - Date.parse(d.health_at)) : "";
    setHTML(c[6], m.health ? "<span class=\"" + (HEALTH[m.health] || "") + "\">" + esc(m.health) + "</span><span class=\"small\">" + esc(age) + "</span>" : "-");
    setClass(c[6], "cut keep" + (m.health ? "" : " zero"));
    var clean = m.housekept_at ? "housekeeping " + span(at - Date.parse(m.housekept_at + "")) + " ago: " + m.housekept : m.housekept ? "housekeeping: " + m.housekept : "";
    setTitle(c[6], [m.health_why, clean].filter(Boolean).join("\n"));
    setText(c[7], m.disk ? m.disk_max + "%" : "-"); setClass(c[7], "num" + (!m.disk ? " zero" : m.disk_max >= 95 ? " crit" : m.disk_max >= 80 ? " warn" : "")); setTitle(c[7], m.disk);
  });
  setText($("machines-sub"), on.filter(function (m) { return byName[m.name]; }).length + " online · " + off.filter(function (m) { return byName[m.name]; }).length + " offline");

  var rByName = {}; rented.forEach(function (r) { rByName[r.name] = r; });
  var rbox = $("rented");
  if (!rbox._total) { rbox._total = el("div", "row total"); for (var i = 0; i < 8; i++) rbox._total.appendChild(el("div", i === 3 || i === 7 ? "num" : "")); rbox._total.children[0].textContent = "Total"; }
  table(rbox, [["box"], ["status"], ["provider"], ["$ / hour", "num"], ["rented"], ["return by"], ["left", "keep"], ["month", "num"]], rented.map(function (r) { return r.name; }), function (r, k) {
    var b = rByName[k], c = r.c, due = b.return_by ? Date.parse(b.return_by) - at : null;
    setText(c[0], b.name); setClass(c[0], "name");
    setPill(c[1].pill, due === null ? "no return" : due < 0 ? "overdue" : "on time", due === null ? "warning" : due < 0 ? "critical" : "good");
    setText(c[2], (b.provider + " " + b.market).trim()); setClass(c[2], "cut");
    setHTML(c[3], b.price ? "$" + esc(b.price) + (b.price_from === "recalled" ? "<span class=\"small\"> recalled</span>" : "") : "-"); setClass(c[3], "num" + (b.price ? "" : " zero"));
    setText(c[4], when(b.rented_at)); setClass(c[4], "cut"); setTitle(c[4], b.rented_at);
    setText(c[5], b.return_by ? when(b.return_by) : "-"); setClass(c[5], "cut" + (b.return_by ? "" : " zero")); setTitle(c[5], b.return_by);
    setText(c[6], due === null ? "-" : due < 0 ? "overdue " + span(-due) : span(due)); setClass(c[6], "keep mono" + (due === null ? " zero" : due < 0 ? " crit" : ""));
    setText(c[7], money(b.month_cents)); setClass(c[7], "num");
  }, rented.length ? rbox._total : null);
  setText(rbox._total.children[3], money(d.rate_cents));
  setText(rbox._total.children[7], money(rented.reduce(function (a, b) { return a + b.month_cents; }, 0)));
  setText($("rented-sub"), rented.length ? rented.length + " box" + (rented.length === 1 ? "" : "es") + " · " + money(d.rate_cents) + " an hour" + (overdue ? " · " + overdue + " overdue" : "") : "none");

  mg.sort(function (a, b) { return onlineRank(a.online) - onlineRank(b.online) || a.name.localeCompare(b.name); });
  var mByName = {}; mg.forEach(function (m) { mByName[m.name] = m; });
  table($("managed"), [["host"], ["status"], ["os"], ["serves", "keep"]], mg.map(function (m) { return m.name; }), function (r, k) {
    var m = mByName[k], c = r.c, o = ONLINE[m.online];
    setText(c[0], m.name); setClass(c[0], "name");
    setPill(c[1].pill, o ? o[0] : "-", o ? o[1] : "neutral", peerTitle(m, o));
    setText(c[2], (m.os + " " + m.arch).trim() || "-"); setClass(c[2], "cut" + (m.os ? "" : " zero"));
    setText(c[3], m.serves || "-"); setClass(c[3], "cut keep" + (m.serves ? "" : " zero"));
  });
  setText($("managed-sub"), mg.filter(function (m) { return m.online === "online"; }).length + " online · " + mg.filter(function (m) { return m.online === "offline"; }).length + " offline");
}

// ---------- the index page ----------
var UP = { up: ["up", "good"], down: ["down", "critical"] };
function renderIndex(d) {
  var ss = d.services || [], byName = {};
  ss.forEach(function (s) { byName[s.name] = s; });
  setText($("s-count"), ss.length);
  table($("services"), [["service"], ["status"], ["what it is"], ["link", "keep"], ["machine"]], ss.map(function (s) { return s.name; }), function (r, k) {
    var s = byName[k], c = r.c, u = UP[s.status];
    setText(c[0], s.name); setClass(c[0], "name");
    setPill(c[1].pill, u ? u[0] : "-", u ? u[1] : "neutral", u ? (s.code ? "HTTP " + s.code : "no answer") + " to a HEAD, checked once a minute while the page is open" : "not checked yet");
    setText(c[2], s.description || "-"); setClass(c[2], s.description ? "" : "zero");
    setHTML(c[3], [s.url].concat(s.aliases || []).map(function (h) { return "<a href=\"" + esc(h) + "\">" + esc(h.replace(/^https?:\/\//, "").replace(/\/$/, "")) + "</a>"; }).join(""));
    setClass(c[3], "links keep");
    setText(c[4], s.machine); setClass(c[4], "cut");
  });
  setText($("services-sub"), ss.filter(function (s) { return s.status === "up"; }).length + " up · " + ss.filter(function (s) { return s.status === "down"; }).length + " down");
}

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
document.querySelectorAll(".panel").forEach(function (p) {
  var h = p.querySelector(".panel-head"), id = PAGE + "-fold-" + p.querySelector("h2").textContent.trim().toLowerCase(), b = el("button", "fold");
  b.type = "button"; b.title = "Collapse"; b.setAttribute("aria-label", "Collapse table");
  try { if (localStorage.getItem(id) === "1") p.classList.add("folded"); } catch (e) {}
  b.addEventListener("click", function () { p.classList.toggle("folded"); b.title = p.classList.contains("folded") ? "Expand" : "Collapse"; try { localStorage.setItem(id, p.classList.contains("folded") ? "1" : "0"); } catch (e) {} });
  h.appendChild(b);
});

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
  try { if (PAGE === "fleet") renderFleet(j.data); else renderIndex(j.data); } catch (e) { console.error(e); }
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
