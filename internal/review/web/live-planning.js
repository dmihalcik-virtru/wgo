/* Board-wide sprint planning view (spec/gh-120.md). The snapshot is the only
 * data source; the page never queries Jira or writes sprint membership. */
(function () {
  "use strict";

  function logic() {
    var P = {};
    P.categories = [{ key: "done", label: "Done" }, { key: "in_progress", label: "In Progress" }, { key: "todo", label: "To Do" }];
    P.num = function (n) { return String(Math.round(n * 100) / 100); };
    P.points = function (t) {
      if (!t || t.story_points_known !== true) return { kind: "unknown", text: "points unknown" };
      if (typeof t.story_points !== "number" || !isFinite(t.story_points)) return { kind: "unestimated", text: "unestimated" };
      return { kind: "known", value: t.story_points, text: P.num(t.story_points) + " points" };
    };
    P.progress = function (nodes) {
      var parts = P.categories.map(function (c) { return { key: c.key, label: c.label, count: 0, points: 0 }; });
      var by = { done: parts[0], in_progress: parts[1], todo: parts[2] };
      var out = { parts: parts, denominator: 0, unknownStatus: 0, unknownStatusPoints: 0, unknownStatusEstimated: 0, unestimated: 0, unknownPoints: 0 };
      nodes.forEach(function (n) {
        var t = n.ticket, p = P.points(t), part = by[t.status_category];
        if (p.kind === "unestimated") out.unestimated++;
        if (p.kind === "unknown") out.unknownPoints++;
        if (!part) { out.unknownStatus++; if (p.kind === "known") { out.unknownStatusPoints += p.value; out.unknownStatusEstimated++; } return; }
        part.count++;
        if (p.kind === "known") { part.points += p.value; out.denominator += p.value; }
      });
      return out;
    };
    P.assignees = function (nodes) {
      var groups = new Map();
      nodes.forEach(function (n) {
        var t = n.ticket, name = t.assignee || "unassigned", p = P.points(t);
        if (!groups.has(name)) groups.set(name, { name: name, count: 0, known: 0, points: 0, unestimated: 0, unknown: 0 });
        var g = groups.get(name); g.count++;
        if (p.kind === "known") { g.points += p.value; g.known++; }
        else if (p.kind === "unestimated") g.unestimated++;
        else g.unknown++;
      });
      return Array.from(groups.values()).sort(function (a, b) { return a.name.localeCompare(b.name); });
    };
    P.future = function (snap) {
      return ((snap && snap.nodes) || []).filter(function (n) { return n && n.kind === "sprint" && n.sprint && n.sprint.state === "future"; })
        .sort(function (a, b) { return (Date.parse(a.sprint.start || "") || 0) - (Date.parse(b.sprint.start || "") || 0) || a.sprint.id - b.sprint.id; });
    };
    P.model = function (snap, query, outside) {
      var source = snap && snap.sources && snap.sources.jira_planning || null;
      var planning = snap && snap.planning || null;
      var future = P.future(snap);
      var gap = "";
      if (!source || source.detail && source.detail.indexOf("no [jira] board") >= 0) gap = "No [jira] board is configured. Set [jira] board = <id> in ~/.wgo/config.toml.";
      else if (!future.length) gap = source && source.detail && source.detail.indexOf("no future sprints") >= 0 ? "This board has no future sprints. Create one on the board or refresh its sprint list." : "Future sprints are unavailable. " + ((source && source.detail) || "Refresh the board's sprint list.");
      else if (!planning) gap = "The board-wide planning search is " + (source && source.state || "unknown") + ". " + ((source && source.detail) || "Run wgo dash --json --refresh and check twg whoami.");
      if (gap) return { gap: gap, source: source, future: future, planning: planning };
      var byKey = new Map(), bySprint = new Map();
      (snap.nodes || []).forEach(function (n) { if (n && n.ticket && n.ticket.system === "jira") byKey.set(n.ticket.key, n); });
      (planning.sprints || []).forEach(function (s) { bySprint.set(s.id, s.keys || []); });
      function nodes(keys) { return keys.map(function (k) { return byKey.get(k); }).filter(Boolean); }
      var vis = query && query.vis, inside = function (n) { return !vis || vis.has(n.id); };
      var columns = future.map(function (n) {
        var keys = bySprint.get(n.sprint.id) || [], tickets = nodes(keys);
        return { node: n, keys: keys, tickets: tickets, progress: P.progress(tickets), assignees: P.assignees(tickets), matches: tickets.filter(inside).length, missing: keys.length - tickets.length };
      });
      var candidates = nodes(planning.candidates || []);
      return { source: source, planning: planning, columns: columns, candidates: candidates, candidateCount: (planning.candidates || []).length,
        candidateMatches: candidates.filter(inside).length, missingCandidates: (planning.candidates || []).length - candidates.length,
        inside: inside, hide: outside === "hide", filtered: !!vis };
    };
    return P;
  }

  if (typeof module !== "undefined" && module.exports) module.exports = logic;
  if (typeof window === "undefined" || !window.WGOLive || typeof document === "undefined") return;

  var L = window.WGOLive, P = logic(), current = null, host = null, rows = [], focusId = null;
  function el(tag, cls, value, parent) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (value != null) n.textContent = value;
    if (parent) parent.appendChild(n);
    return n;
  }
  function plural(n, word) { return n + " " + word + (n === 1 ? "" : "s"); }
  function date(s) { var d = String(s || ""); return d ? d.slice(0, 10) : "date unknown"; }
  function fetched(p) { return p.fetched_at || "time unknown"; }
  function notes(m) {
    var p = m.planning, s = m.source, n = [];
    if (p.truncated) n.push("truncated at " + p.limit + "; counts are partial");
    if (p.skipped) n.push(p.skipped + " unreadable results omitted; counts are partial");
    if (s.state === "stale") n.push("stale search");
    if (s.state === "error") n.push("Jira lookups are unavailable; showing the last fetched search. " + (s.detail || "Check twg whoami."));
    if (s.parts && s.parts[0] && s.parts[0].error) n.push("last search failed: " + s.parts[0].error);
    return n;
  }
  function render(ctx) {
    current = ctx; host = ctx.container;
    if (!ctx.snapshot) return;
    if (ctx.reason === "selection" && host.querySelector(".pv")) { selection(); return; }
    var active = document.activeElement, key = active && host.contains(active) && active.dataset && active.dataset.key;
    var top = host.scrollTop;
    host.textContent = "";
    host.classList.add("pv-host");
    rows = [];
    var root = el("div", "pv", null, host), m = P.model(ctx.snapshot, ctx.query, ctx.getState("outside"));
    root.addEventListener("click", click);
    root.addEventListener("keydown", keydown);
    el("h2", null, "Sprint planning", root);
    if (m.gap) {
      var gap = el("div", "pv-gap", null, root);
      gap.setAttribute("role", "status");
      el("p", null, m.gap, gap);
      if (m.source && m.source.parts) m.source.parts.forEach(function (part) { if (part.error) el("p", null, "Last search error: " + part.error, gap); });
      el("p", null, "Board-wide coverage is unknown; no ticket count is inferred. No capacity forecast is made.", gap);
      return;
    }
    var p = m.planning;
    el("p", "pv-scope", "Board-wide scope (saved filter " + p.filter_id + ") · " + p.returned + " returned of up to " + p.limit + " tickets · fetched " + fetched(p) + " · " + m.source.state, root);
    notes(m).forEach(function (n) { el("p", "pv-note", n, root); });
    el("p", "pv-note", "Points describe fetched tickets only. No capacity forecast is made.", root);
    el("p", "pv-note", "Scroll across the columns for later sprints and unscheduled candidates.", root);
    var cols = el("div", "pv-columns", null, root);
    cols.tabIndex = 0;
    cols.setAttribute("aria-label", "Future sprint columns and unscheduled candidates; scroll horizontally");
    cols.addEventListener("keydown", function (ev) {
      if (ev.target !== cols || (ev.key !== "ArrowRight" && ev.key !== "ArrowLeft")) return;
      ev.preventDefault();
      cols.scrollLeft += ev.key === "ArrowRight" ? 320 : -320;
    });
    m.columns.forEach(function (c) { column(cols, c, m); });
    candidates(cols, m);
    host.scrollTop = top;
    if (key) { var back = Array.prototype.filter.call(root.querySelectorAll("[data-key]"), function (n) { return n.dataset.key === key; })[0]; if (back) back.focus({ preventScroll: true }); }
    selection();
  }
  function column(parent, c, m) {
    var sp = c.node.sprint, p = m.planning, card = el("section", "pv-column", null, parent);
    card.setAttribute("aria-label", (sp.name || "Sprint " + sp.id) + ", future sprint");
    el("h3", null, sp.name || "Sprint " + sp.id, card);
    el("p", "pv-dates", date(sp.start) + " to " + date(sp.end), card);
    el("p", "pv-goal" + (sp.goal ? "" : " empty"), sp.goal || "no sprint goal", card);
    var coverage = "Board-wide · " + plural(c.keys.length, "ticket") + " returned · search " + p.returned + " of up to " + p.limit;
    if (p.truncated || p.skipped) coverage += " · partial";
    if (c.missing) coverage += " · " + c.missing + " missing from snapshot";
    el("p", "pv-coverage", coverage, card);
    el("p", "pv-match", c.matches + " of " + c.keys.length + " tickets match this query", card);
    var pr = c.progress;
    el("h4", null, "Points by status of fetched tickets", card);
    var bar = el("div", "pv-points", null, card);
    bar.setAttribute("aria-label", "Story points by ticket status; denominator is points with known status category");
    if (pr.denominator > 0) pr.parts.forEach(function (part) {
      if (part.points <= 0) return;
      var seg = el("button", "pv-seg " + part.key, null, bar);
      seg.type = "button"; seg.style.width = Math.max(0, 100 * part.points / pr.denominator) + "%";
      seg.dataset.action = "category"; seg.dataset.category = part.key; seg.dataset.key = "cat:" + sp.id + ":" + part.key;
      seg.setAttribute("aria-label", part.label + ": " + P.num(part.points) + " points, " + plural(part.count, "ticket") + ". Filter status_category:" + part.key);
      seg.title = seg.getAttribute("aria-label");
    });
    else el("span", "pv-empty", "No estimated points with known status", bar);
    var labels = el("ul", "pv-labels", null, card);
    pr.parts.forEach(function (part) {
      var item = el("li", null, null, labels), btn = el("button", "pv-part " + part.key, null, item);
      btn.type = "button"; btn.dataset.action = "category"; btn.dataset.category = part.key; btn.dataset.key = "label:" + sp.id + ":" + part.key;
      btn.setAttribute("aria-pressed", String(L.clauseActive(current.getState("q"), current.registry, "status_category", part.key)));
      el("span", "pv-swatch", null, btn).setAttribute("aria-hidden", "true");
      btn.appendChild(document.createTextNode(part.label + ": " + P.num(part.points) + " points · " + plural(part.count, "ticket")));
    });
    var apart = [];
    if (pr.unestimated) apart.push(pr.unestimated + " unestimated");
    if (pr.unknownPoints) apart.push(pr.unknownPoints + " with points unknown");
    if (pr.unknownStatus) apart.push(pr.unknownStatus + " unknown status (" + (pr.unknownStatusEstimated ? P.num(pr.unknownStatusPoints) + " points" : "no estimated points") + " outside bar)");
    if (apart.length) el("p", "pv-note", apart.join(" · "), card);
    el("h4", null, "Assignees of fetched tickets", card);
    var assignees = el("ul", "pv-assignees", null, card);
    c.assignees.forEach(function (a) {
      var extra = a.unestimated ? " · " + a.unestimated + " unestimated" : "";
      if (a.unknown) extra += " · " + a.unknown + " with points unknown";
      el("li", null, a.name + ": " + plural(a.count, "ticket") + " · " + (a.known ? P.num(a.points) + " points" : "no estimated points") + extra, assignees);
    });
    if (!c.assignees.length) el("li", null, "No tickets returned", assignees);
  }
  function candidates(parent, m) {
    var section = el("section", "pv-candidates", null, parent), p = m.planning;
    el("h3", null, "Unscheduled candidates", section);
    var count = "Board-wide · " + plural(m.candidateCount, "ticket") + " returned, not done and in no active or future sprint";
    if (p.truncated || p.skipped) count += " · partial board search";
    el("p", "pv-coverage", count, section);
    var summary = el("p", "pv-match", m.candidateMatches + " of " + m.candidateCount + " tickets match this query", section);
    if (m.filtered && m.candidateMatches < m.candidateCount) {
      var btn = el("button", null, m.hide ? "Show tickets outside query" : "Hide tickets outside query", summary);
      btn.type = "button"; btn.dataset.action = "outside"; btn.dataset.key = "outside";
    }
    var scroll = el("div", "pv-scroll", null, section), table = el("table", "pv-table", null, scroll);
    var thead = el("thead", null, null, table), headings = el("tr", null, null, thead);
    ["Ticket", "Summary", "Type", "Points", "Assignee", "Parent"].forEach(function (h) { el("th", null, h, headings); });
    var body = el("tbody", null, null, table);
    m.candidates.forEach(function (n) {
      if (m.hide && !m.inside(n)) return;
      var t = n.ticket, tr = el("tr", m.inside(n) ? "" : "outside", null, body);
      tr.dataset.id = n.id; tr.setAttribute("aria-selected", String(current.store.selection.has(n.id)));
      var keyCell = el("td", null, null, tr);
      current.dom.link(keyCell, t.key || n.label, t.url);
      el("td", null, t.title || "summary unknown", tr);
      el("td", null, t.type || "unknown", tr);
      el("td", null, P.points(t).text, tr);
      el("td", null, t.assignee || "unassigned", tr);
      el("td", null, t.parent && t.parent.key || "none", tr);
      rows.push(tr);
    });
    if (!rows.length) el("p", "pv-note", "No candidates were returned for the current view.", section);
    if (!rows.some(function (r) { return r.dataset.id === focusId; })) focusId = rows[0] && rows[0].dataset.id;
    rove();
  }
  function rove() {
    rows.forEach(function (r) {
      var on = r.dataset.id === focusId;
      r.tabIndex = on ? 0 : -1;
      Array.prototype.forEach.call(r.querySelectorAll("a, button"), function (a) { a.tabIndex = on ? 0 : -1; });
    });
  }
  function selection() {
    if (!current) return;
    rows.forEach(function (r) { var on = current.store.selection.has(r.dataset.id); r.classList.toggle("selected", on); r.setAttribute("aria-selected", String(on)); });
  }
  function click(ev) {
    var act = ev.target.closest("[data-action]");
    if (act) {
      if (act.dataset.action === "outside") current.setState({ outside: current.getState("outside") === "hide" ? "" : "hide" }, { commit: true });
      if (act.dataset.action === "category") current.setQuery(L.toggleClause(current.getState("q"), current.registry, "status_category", act.dataset.category), { commit: true });
      return;
    }
    if (ev.target.closest("a")) return;
    var r = ev.target.closest("tr[data-id]");
    if (r) { focusId = r.dataset.id; rove(); current.select([r.dataset.id], ev.shiftKey || ev.metaKey); }
  }
  function keydown(ev) {
    var r = ev.target.closest && ev.target.closest("tr[data-id]");
    if (!r || ev.target !== r) return;
    if (ev.key === "Enter" || ev.key === " ") { ev.preventDefault(); current.select([r.dataset.id], ev.shiftKey); return; }
    var i = rows.indexOf(r), next = L.nextIndex(rows.length, i, ev.key);
    if (next < 0) return;
    ev.preventDefault(); focusId = rows[next].dataset.id; rove(); rows[next].focus();
    if (rows[next].scrollIntoView) rows[next].scrollIntoView({ block: "nearest" });
  }
  window.WGOLive.registerView({ id: "planning", label: "Planning", question: "What is scheduled in upcoming sprints, and what remains unscheduled on this board?",
    render: render, extract: function (ctx) { return { view: "planning", board: ctx.snapshot && ctx.snapshot.planning ? String(ctx.snapshot.planning.board) : "", cols: "" }; } });
})();
