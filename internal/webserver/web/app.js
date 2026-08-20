'use strict';

// aitop browser view — a PAINT LAYER, and nothing more.
//
// It consumes /api/stream (Server-Sent Events), whose payload carries the cards
// the Go pipeline already built: cards.BuildCards → cards.Sort →
// cards.NestByParent, byte-for-byte the board internal/ui renders. This file
// therefore contains no card model at all: no session→process→usage join, no
// representative-session election, no ordering. That code used to live here, in
// JavaScript, and it drifted from the Go original the moment the TUI grew
// anything new (RFC 0006's whole parity argument, defeated by the mechanism
// chosen to serve it). Whatever the terminal gains, this file now gains with it.
//
// What survives here is presentation: HTML, CSS classes, layout, interaction,
// and the FORMATTING helpers that mirror the Go renderer's own
// (internal/ui/panes/cards/render.go). Those are ported deliberately and are
// the one place a drift is still possible, so each one names the Go function it
// mirrors.
//
// The honesty rule (invariant #2) is load-bearing and it is the same rule in
// the browser as in the terminal: a field the adapter never read renders "—",
// NEVER a fabricated 0, "0s" or "". Two shapes express "unread" in the payload
// and both must be respected:
//   - an ABSENT key (omitempty on the Go side): tokens_in on a card, type on a
//     subagent, started_at on a workflow;
//   - a PRESENT key whose GATE is off: has_tokens/has_context/has_cost/
//     has_tree_burn guard numbers that are serialized even at zero, because
//     with the gate ON a zero is a real reading. Branch on the gate, never on
//     the number. `cost_today_usd: 0` with `has_cost: true` is a confirmed
//     $0.00 and must not become "—".

const DASH = '—';
const MAX_SPARK = 48; // points of per-session history kept, in memory, per tab

// Per-session sparkline history lives ONLY here, in the tab's memory. The
// server persists nothing; close the tab and it's gone. That's deliberate and
// honest — we show trend-since-you-opened-this, not a fabricated backfill.
const history = new Map(); // session_id -> {ctx:[], tok:[]}

// Which cards the user has opened. The TUI's equivalent of "expanded" is
// SELECTION (one card at a time, moved with j/k): entering a card is the
// gesture that means "show me everything this one has", and it lifts the
// density caps and unfolds settled workflows. A browser has no cursor to move,
// and it can afford more than one open card at once, so the equivalent chosen
// here is a DISCLOSURE: every card header is a real <button> with
// aria-expanded, toggled by click or Enter/Space, and any number of cards may
// be open. In-memory like the history above — a reload starts collapsed.
const expanded = new Set(); // session_id

const el = {
  board: document.getElementById('board'),
  empty: document.getElementById('empty'),
  raw: document.getElementById('raw'),
  conn: document.getElementById('conn'),
  filterTool: document.getElementById('filter-tool'),
  sortCol: document.getElementById('sort-col'),
  toggleLayout: document.getElementById('toggle-layout'),
  toggleRaw: document.getElementById('toggle-raw'),
  warming: document.getElementById('warming'),
  sysCpu: document.getElementById('sys-cpu'),
  sysCpuVal: document.getElementById('sys-cpu-val'),
  sysMem: document.getElementById('sys-mem'),
  sysMemVal: document.getElementById('sys-mem-val'),
  sysNetVal: document.getElementById('sys-net-val'),
  sysTime: document.getElementById('sys-time'),
};

let lastPayload = null;
let showRaw = false;
// Layout mirrors the TUI's list/grid toggle ('v'). GRID packs cards into as
// many columns as fit (stretched to fill the row); LIST gives each card the
// full page width so the last action shows in full. Persisted per browser.
// Unlike the TUI, GRID does NOT drop the delegated-activity rows: it collapsed
// them there because half a terminal is 24 columns of text, while a 360px CSS
// column wraps them fine. Same content, both layouts.
let layout = localStorage.getItem('aitop.layout') === 'list' ? 'list' : 'grid';

// ---- formatting helpers (each mirrors one Go renderer function) ----------

// friendlyTool mirrors render.go's friendlyTool.
const TOOL_NAMES = {
  'claude-code': 'claude code',
  'codex': 'codex',
  'cursor': 'cursor',
  'cursor-agent': 'cursor agent',
  'opencode': 'opencode',
};
function friendlyTool(tool) {
  if (TOOL_NAMES[tool]) return TOOL_NAMES[tool];
  return (tool || '').replace(/^unknown:/, '');
}
function toolClass(tool) {
  if (TOOL_NAMES[tool]) return tool; // css var --tool-<name>
  return 'unknown';
}

// fmtTokens mirrors render.go's formatTokens, including the 999_500 promotion
// threshold — at the literal million, the "k" branch's rounding would print
// "1000k" on one card next to "1.0M" on another for the same quantity.
function fmtTokens(n) {
  if (n >= 999500) return (n / 1_000_000).toFixed(1) + 'M';
  if (n >= 1000) return (n / 1000).toFixed(0) + 'k';
  return String(n);
}
// pctLabel mirrors widgets.PctLabel.
function pctLabel(p) { return Math.round(p) + '%'; }

// gaugeVar mirrors theme.GaugeColor: <50 good, <80 warn, else bad.
function gaugeVar(p) {
  if (p >= 80) return 'var(--bad)';
  if (p >= 50) return 'var(--warn)';
  return 'var(--good)';
}

// lastPathSegment / fallbackTitle mirror the same-named Go helpers: a card with
// no real title shows its project directory, rendered muted so it is visibly a
// placeholder and not mistaken for the tool's own title.
function lastPathSegment(path) {
  if (!path) return '';
  const trimmed = path.replace(/\/+$/, '');
  if (!trimmed) return '';
  const i = trimmed.lastIndexOf('/');
  return i < 0 ? trimmed : trimmed.slice(i + 1);
}
function fallbackTitle(c) {
  const proj = lastPathSegment(c.cwd);
  if (proj) return proj;
  return friendlyTool(c.tool) + ' session';
}

// dashIfEmpty mirrors render.go's dashIfEmpty: an absent string is the dash,
// never an empty span pretending the field isn't there.
function dashIfEmpty(s) { return s ? s : DASH; }

function el2(tag, cls, text) {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text != null) n.textContent = text;
  return n;
}
function dashSpan() { return el2('span', 'dash', DASH); }

// ---- span / duration (RFC 0005's two-instants contract) -----------------

// MAX_SPAN_MS mirrors render.go's maxRenderableSpan: a second belt over the
// adapter's own plausibility bound, because these readings can also arrive
// from a future external plugin, and "—" is the right answer for a figure no
// clock could have produced.
const MAX_SPAN_MS = 365 * 24 * 3600 * 1000;

// spanLabel mirrors render.go's spanLabel and follows the domain contract for
// the (started_at, last_active_at, duration_read) triple exactly:
//   - either instant missing -> "—". Never "0s": a single-line transcript
//     genuinely spans zero measurable time, so "0s" is a READING and may not
//     double as the empty value.
//   - both instants + read -> the closed span.
//   - both instants + !read -> a FLOOR, marked "≥".
function spanLabel(startISO, lastISO, read) {
  if (!startISO || !lastISO) return DASH;
  const a = Date.parse(startISO), b = Date.parse(lastISO);
  if (Number.isNaN(a) || Number.isNaN(b)) return DASH;
  const d = b - a;
  if (d < 0 || d > MAX_SPAN_MS) return DASH;
  return (read ? '' : '≥') + fmtDuration(d);
}

// fmtDuration mirrors render.go's formatDuration ("3m08s", "10m41s", "45s",
// "1h02m") so a reading taken from the harness's own transcripts can be
// compared against the harness's own workflow board at a glance.
function fmtDuration(ms) {
  const sec = Math.trunc(ms / 1000);
  const h = Math.trunc(sec / 3600), m = Math.trunc(sec / 60) % 60, s = sec % 60;
  if (h > 0) return `${h}h${String(m).padStart(2, '0')}m`;
  if (m > 0) return `${m}m${String(s).padStart(2, '0')}s`;
  return `${s}s`;
}

// ---- delegated activity (RFC 0004/0005) ---------------------------------

const SUBAGENT_GLYPH = '◇';
const WORKFLOW_GLYPH = '⧉';

// Density caps, mirroring render.go's. A card AT REST must never grow without
// bound, so its overflow collapses into one "+N more" line; an OPEN card has
// no cap at all, because opening it is the user asking for everything it has.
const MAX_INLINE_SUBAGENTS = 3;
const MAX_INLINE_SUBAGENTS_OPEN = 8;
const MAX_INLINE_WORKFLOWS = 2;
const MAX_INLINE_WORKFLOW_AGENTS = 8;

// GENERIC_AGENT_TYPE is the agentType Claude Code writes when a workflow
// spawned an agent without naming a dedicated one. Repeated down nine rows it
// distinguishes no agent from any other, so the row drops the segment — which
// is NOT the same as claiming the type is unknown: an agent whose type was
// never read still renders "—" (see agentRow). Only ever compared, never shown.
const GENERIC_AGENT_TYPE = 'workflow-subagent';

// stateBadge for a subagent, mirroring render.go's subagentStateBadge. The
// empty state — "nothing on disk said either way", every plain Task subagent
// outside a workflow — returns NO badge at all. That is the invariant: the row
// renders, claiming neither running nor done. `interrupted` gets a badge of its
// own (warn, not good): finished without a result, and nothing about it may
// read as live work.
function agentStateBadge(state) {
  switch (state) {
    case 'running': return ['● running', 'sb--running'];
    case 'done': return ['✓ done', 'sb--done'];
    case 'interrupted': return ['⊘ interrupted', 'sb--interrupted'];
    default: return ['', ''];
  }
}
// spanSelfQualifying mirrors the Go helper: when the row carries a state badge,
// the badge says what the duration beside it means and the figure prints plain.
// With no badge the figure stands alone, and a bare "3m08s" next to a
// possibly-still-running agent reads as a total nobody measured — so it gets
// "≥". Written against agentStateBadge, not a second list of terminal states,
// so the two cannot drift.
function spanSelfQualifying(state) { return agentStateBadge(state)[0] !== ''; }

// agentTokens mirrors render.go's agentTokens. The two figures are two
// different KINDS of number and are labelled as such: ctx↑ is the agent's
// context window this turn (a size, dominated by cache, never additive),
// burn↓ its cumulative output (a total). burn comes from burn_out, never
// tokens_out — that one is only the LAST turn's output. burn_read=false makes
// the total a floor and prints "≥". Nothing read at all is "—", not "↑0 ↓0".
function agentTokens(a) {
  let ctx = DASH, burn = DASH;
  if (a.tokens_in > 0) ctx = 'ctx↑' + fmtTokens(a.tokens_in);
  if (a.burn_out > 0) burn = 'burn↓' + (a.burn_read ? '' : '≥') + fmtTokens(a.burn_out);
  if (ctx === DASH && burn === DASH) return DASH;
  return ctx + ' ' + burn;
}

// agentRow mirrors render.go's subagentRow: "◇ [<type> · ]<model> · <tokens> ·
// <span>", with the state kept beside the row instead of baked into the text,
// so an unknown state is omitted rather than guessed.
function agentRow(a, indent) {
  const glyph = indent > 0 ? '↳ ' + SUBAGENT_GLYPH : SUBAGENT_GLYPH;
  let head = glyph;
  if (a.type !== GENERIC_AGENT_TYPE) head += ' ' + dashIfEmpty(a.type) + ' ·';
  const text = `${head} ${dashIfEmpty(a.model)} · ${agentTokens(a)} · ` +
    spanLabel(a.started_at, a.last_active_at, a.duration_read && spanSelfQualifying(a.state));
  // hint is hover-only and shows only what was actually read (the delegated
  // task's own description). It is the browser affordance the terminal row has
  // no room for; it adds no visible column and invents nothing.
  return { text, state: a.state, indent, dim: indent > 0, hint: a.title || '' };
}

// workflowSettled mirrors the Go helper, and it is deliberately stricter than
// "running == 0": an agent whose state is "" is the adapter saying nothing on
// disk settled it either way, so a workflow holding one has been observed
// INCOMPLETELY, not observed to finish. agents_read guards the same thing one
// level up — a workflow whose dir could not be listed has no agents to judge,
// and an empty list must never read as "all finished".
function workflowSettled(w) {
  const agents = w.agents || [];
  if (!w.agents_read || agents.length === 0) return [false, 0];
  let interrupted = 0;
  for (const a of agents) {
    if (a.state === 'done') continue;
    if (a.state === 'interrupted') { interrupted++; continue; }
    return [false, 0];
  }
  return [true, interrupted];
}

// workflowRow mirrors render.go's workflowRow: "⧉ <name> · N agents · M
// running · <elapsed>".
//
// The agent count is a number only when the dir was actually listed
// (agents_read) — "0 agents" for something nobody counted is a claim, not a
// reading. The running count is a number only when EVERY listed agent carried
// a state, because "M running" is a statement about the whole workflow and one
// unplaceable agent makes it unsayable. A settled workflow says "✓ done"
// instead of counting to zero, and an interruption is PROMOTED onto this
// headline rather than folded away with the rows below it — it is the one thing
// in a finished batch a reader must not miss. No summed token figure, ever:
// adding N agents' context windows corresponds to no real quantity.
function workflowRow(w) {
  const agents = w.agents || [];
  let running = 0, stateKnown = agents.length > 0;
  for (const a of agents) {
    if (!a.state) stateKnown = false;
    if (a.state === 'running') running++;
  }
  const agentLabel = w.agents_read ? String(agents.length) : DASH;
  let runLabel = stateKnown ? String(running) : DASH;
  const elapsed = spanLabel(w.started_at, w.last_active_at, w.duration_read);

  const [settled, interrupted] = workflowSettled(w);
  if (settled) {
    runLabel = interrupted > 0 ? `✓ done, ${interrupted} interrupted` : '✓ done';
    return {
      text: `${WORKFLOW_GLYPH} ${dashIfEmpty(w.name)} · ${agentLabel} agents · ${runLabel} · ${elapsed}`,
      settled: true,
    };
  }
  return {
    text: `${WORKFLOW_GLYPH} ${dashIfEmpty(w.name)} · ${agentLabel} agents · ${runLabel} running · ${elapsed}`,
    settled: false,
  };
}

// treeSummaryRow mirrors render.go's treeSummaryRow: the line that spells out
// what a cramped "Σ" column can only gesture at — how many agents were summed,
// and, for a BORROWED reading, whose tree it is.
//
// tree_source is the gate ("" = there is no tree and every Tree* number is
// meaningless). tree_source == "linked" means the numbers belong to
// tree_session_id, not to this card, and the label must name that session:
// hiding whose six figures these are would be worse than not showing them, so
// the attribution rides along in every layout.
//
// Arrows without figures, exactly as the terminal: the summed burn IS real and
// additive, but its ↑ half is dominated by prompt caching (hundreds against
// hundreds of thousands on ↓), a real number carrying no signal. The per-agent
// rows below keep the figures worth reading — which is also why
// tree_burn_partial is not painted here: with no figure on the line there is
// nothing left for a "≥" to qualify, and the floor marker does appear where the
// floors are, on each agent's burn↓≥ and span ≥.
function treeSummaryRow(c) {
  if (!c.tree_source || !c.tree_agents) return null;
  let label = 'Σ tree';
  if (c.tree_source === 'linked') label = 'Σ tree of ' + shortSessionID(c.tree_session_id);
  const tokens = c.has_tree_burn ? '↑ ↓ (Σ burn)' : DASH;
  return { text: `${label} · ${c.tree_agents} agents · ${tokens}`, dim: true };
}

// shortSessionID mirrors the Go helper: it TRUNCATES a real id, it never
// rewrites one — the prefix shown is the id's real prefix.
function shortSessionID(id) {
  const r = [...(id || '')];
  return r.length <= 8 ? (id || '') : r.slice(0, 8).join('') + '…';
}

function moreRow(glyph, n, noun, indent) {
  return { text: `${glyph} +${n} more ${noun}`, indent, dim: true };
}

// activityRows mirrors render.go's activityRows, in the same order: the tree
// aggregate first, then standalone subagents, then workflows (each with its
// description, phase line and agent rows), every group capped with a "+N more".
// Returns [] when the adapter read nothing — a card that delegates nothing
// grows no rows at all.
function activityRows(c, open) {
  const rows = [];

  const tree = treeSummaryRow(c);
  if (tree) rows.push(tree);

  const subs = c.subagents || [];
  if (subs.length > 0) {
    const limit = open ? MAX_INLINE_SUBAGENTS_OPEN : MAX_INLINE_SUBAGENTS;
    const shown = Math.min(subs.length, limit);
    for (const s of subs.slice(0, shown)) rows.push(agentRow(s, 0));
    if (subs.length > shown) rows.push(moreRow(SUBAGENT_GLYPH, subs.length - shown, 'subagents', 0));
  }

  const wfs = c.workflows || [];
  if (wfs.length > 0) {
    const shown = open ? wfs.length : Math.min(wfs.length, MAX_INLINE_WORKFLOWS);
    for (const w of wfs.slice(0, shown)) {
      const head = workflowRow(w);
      rows.push({ text: head.text, live: !head.settled });
      // Description and phases ride on EVERY card that has a workflow, open or
      // not: they are what the ⧉ line's name can only hint at, and a board
      // where only the open card says what its workflow is doing is a board you
      // have to click through to read. Each appears only when actually read — an
      // unparseable script grows no blank line.
      if (w.description) rows.push({ text: w.description, indent: 1 });
      // A SETTLED workflow folds to headline + description while the card is at
      // rest: a dozen identical "✓ done" lines describe work nobody can act on
      // and crowd out the cards that still have something happening. Opening
      // the card still unfolds it — that promise does not stop applying because
      // the batch finished — and the interruption was already promoted onto the
      // headline above, so the fold can never hide bad news.
      if (workflowSettled(w)[0] && !open) continue;
      const phases = w.phases || [];
      if (phases.length > 0) {
        rows.push({ text: 'fases: ' + phases.join(' · '), indent: 1, dim: true });
      }
      const agents = w.agents || [];
      const ashown = open ? agents.length : Math.min(agents.length, MAX_INLINE_WORKFLOW_AGENTS);
      for (const a of agents.slice(0, ashown)) rows.push(agentRow(a, 1));
      if (agents.length > ashown) rows.push(moreRow('↳', agents.length - ashown, 'agents', 1));
    }
    if (wfs.length > shown) rows.push(moreRow(WORKFLOW_GLYPH, wfs.length - shown, 'workflows', 0));
  }
  return rows;
}

// activityBadge mirrors render.go's activityBadge: bare counts of what the
// adapter read ("◇3 ⧉1"), "" when it read nothing. Counts only — never a
// state, a name or a token figure, none of which fit a header honestly.
function activityBadge(c) {
  const parts = [];
  if ((c.subagents || []).length) parts.push(SUBAGENT_GLYPH + c.subagents.length);
  if ((c.workflows || []).length) parts.push(WORKFLOW_GLYPH + c.workflows.length);
  return parts.join(' ');
}

// hasRunningWorkflowAgent mirrors render.go's function of the same name, and it
// is the ONLY thing allowed to light the live-workflow signal (the animated
// border in the terminal, the animated ring in CSS here). Only the literal
// "running" state counts — the adapter sets it from a journal entry that
// started with no matching result. "" is "nothing on disk said either way" and
// must stay dark, as must a stale mtime, a guess, or the mere existence of a
// workflow directory.
function hasRunningWorkflowAgent(c) {
  for (const w of (c.workflows || [])) {
    for (const a of (w.agents || [])) {
      if (a.state === 'running') return true;
    }
  }
  return false;
}

// ---- sparkline ----------------------------------------------------------

function sparkline(values, w, h, stroke) {
  if (!values || values.length < 2) return null;
  const max = Math.max(...values, 1);
  const min = Math.min(...values, 0);
  const span = max - min || 1;
  const stepX = w / (values.length - 1);
  const pts = values.map((v, i) => {
    const x = i * stepX;
    const y = h - ((v - min) / span) * (h - 2) - 1;
    return x.toFixed(1) + ',' + y.toFixed(1);
  }).join(' ');
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('width', w); svg.setAttribute('height', h);
  svg.setAttribute('class', 'metric-spark');
  const poly = document.createElementNS('http://www.w3.org/2000/svg', 'polyline');
  poly.setAttribute('points', pts);
  poly.setAttribute('fill', 'none');
  poly.setAttribute('stroke', stroke);
  poly.setAttribute('stroke-width', '1.3');
  svg.appendChild(poly);
  return svg;
}

// ---- agentic suggestion (read-only: copy, never execute) ---------------

// Point at a "—" an /aitop-enhance pass could fill, or an unknown tool an
// /aitop-adapter run could cover — and hand over the ready command. We only
// COPY it: running it is a human's job in Claude Code. This is the honest way
// to "induce evolution" without inverting the read-only invariant.
function suggestionFor(c) {
  if (c.tool.startsWith('unknown:')) {
    const name = c.tool.replace(/^unknown:/, '');
    return { cmd: `/aitop-adapter ${name}`, why: `no dedicated adapter for ${name} yet` };
  }
  if (!c.model) return { cmd: `/aitop-enhance ${c.tool}`, why: 'model shows —' };
  if (!c.has_context) return { cmd: `/aitop-enhance ${c.tool}`, why: 'context % shows —' };
  return null;
}

async function copyCmd(text, btn) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const ta = document.createElement('textarea');
    ta.value = text; document.body.appendChild(ta); ta.select();
    try { document.execCommand('copy'); } catch {}
    ta.remove();
  }
  const old = btn.textContent;
  btn.textContent = 'copied ✓';
  btn.classList.add('copied');
  setTimeout(() => { btn.textContent = old; btn.classList.remove('copied'); }, 1400);
}

// ---- render -------------------------------------------------------------

// A card is three blocks so the CSS can re-flow them per layout:
//   .card-main     — title, badges, tool/cwd, last action (the "what")
//   .card-side     — context, tokens, usage, suggestion (the "how much")
//   .card-activity — the delegated tree: subagents, workflows, agents
// In GRID main/side stack in one narrow column; in LIST they sit side by side
// so the last action gets the full page width. Activity always spans the whole
// card, under both. Same DOM either way.
function renderCard(c) {
  const open = expanded.has(c.session_id);

  const card = el2('div', 'card');
  card.style.setProperty('--tool', `var(--tool-${toolClass(c.tool)})`);
  // depth comes from NestByParent, server-side. The client never computes it
  // and never reorders cards — see connect()/render().
  if (c.depth > 0) {
    card.classList.add('card--child');
    card.style.setProperty('--depth', String(c.depth));
  }
  // The live-workflow signal. Same rule as the terminal's animated border: it
  // acknowledges a journal-confirmed running agent and nothing else, so it goes
  // out by itself the moment the last agent stops.
  if (hasRunningWorkflowAgent(c)) card.classList.add('card--live');

  const zones = el2('div', 'card-zones');
  const main = el2('div', 'card-main');
  const side = el2('div', 'card-side');

  // header — the disclosure. A real <button> so Enter/Space work and screen
  // readers get aria-expanded for free.
  const head = el2('button', 'card-head');
  head.type = 'button';
  head.setAttribute('aria-expanded', String(open));
  head.appendChild(el2('span', 'disclosure', open ? '▾' : '▸'));
  const title = el2('span', 'card-title', c.title || fallbackTitle(c));
  if (!c.title) title.classList.add('card-title--fallback');
  if (c.title_source) title.title = 'title source: ' + c.title_source;
  head.appendChild(title);
  const lineage = lineageParts(c);
  if (lineage.text) {
    const ls = el2('span', 'lineage', lineage.text);
    if (lineage.hint) ls.title = lineage.hint;
    head.appendChild(ls);
  }
  head.addEventListener('click', () => {
    if (open) expanded.delete(c.session_id); else expanded.add(c.session_id);
    render();
  });
  main.appendChild(head);

  // pill row: state badges + tool(model) pill + cwd
  const meta = el2('div', 'card-meta');
  const [badgeText, badgeCls] = cardStateBadge(c.status);
  meta.appendChild(el2('span', `badge ${badgeCls}`, badgeText));
  if (c.kind) meta.appendChild(el2('span', 'badge badge--kind', `[${c.kind}]`));
  const pill = el2('span', 'pill');
  pill.appendChild(document.createTextNode(friendlyTool(c.tool)));
  if (c.model) {
    pill.appendChild(document.createTextNode(' '));
    pill.appendChild(el2('span', 'model', `(${c.model})`));
  }
  meta.appendChild(pill);
  // cwd verbatim: the terminal shortens $HOME to "~", which a browser tab
  // cannot do without knowing the server's home dir — so the real path is
  // shown rather than a guessed abbreviation.
  meta.appendChild(c.cwd ? el2('span', 'cwd', c.cwd) : dashSpan());
  main.appendChild(meta);

  // last action — the session's own last tool call / message
  const action = el2('div', 'action');
  if (c.last_action) { action.textContent = c.last_action; }
  else { action.classList.add('action--empty'); action.textContent = DASH; }
  main.appendChild(action);

  // right zone: context, tokens (or the tree's Σ when the session has no
  // per-session reading of its own — mirrors the terminal gutter's fallback
  // chain), usage, suggestion.
  side.appendChild(contextMetric(c));
  side.appendChild(tokensMetric(c));

  side.appendChild(el2('div', 'usage', usageText(c)));

  const sug = suggestionFor(c);
  if (sug) {
    const wrap = el2('div', 'suggest');
    wrap.appendChild(document.createTextNode(sug.why + ' →'));
    const btn = el2('button', null, `copy ${sug.cmd}`);
    btn.type = 'button';
    btn.title = 'Copy this command, then run it in Claude Code (aitop never runs it for you)';
    btn.addEventListener('click', () => copyCmd(sug.cmd, btn));
    wrap.appendChild(btn);
    side.appendChild(wrap);
  }

  zones.appendChild(main);
  zones.appendChild(side);
  card.appendChild(zones);

  const rows = activityRows(c, open);
  if (rows.length) {
    const act = el2('div', 'card-activity');
    for (const r of rows) act.appendChild(renderActivityRow(r));
    card.appendChild(act);
  }
  return card;
}

// renderActivityRow paints one pre-formatted row. The terminal has to truncate
// these (head- or tail-preserving, depending on whether the row leads with a
// label); CSS wraps instead, so no row ever loses a segment here — the one
// place the browser is strictly better off, and no content decision changes
// because of it.
function renderActivityRow(r) {
  const row = el2('div', 'arow');
  if (r.dim) row.classList.add('arow--dim');
  if (r.indent) row.style.setProperty('--indent', String(r.indent));
  if (r.hint) row.title = r.hint;
  row.appendChild(el2('span', 'arow-text', r.text));
  const [badge, cls] = agentStateBadge(r.state);
  if (badge) row.appendChild(el2('span', `sb ${cls}`, badge));
  return row;
}

// lineageParts mirrors render.go's renderLineage: the activity count badge, the
// tool's own session kind, and the spawn provenance — "▸ spawned by <parent>"
// only when the parent actually resolved to a card on this board, otherwise
// "▸ spawned (parent not on board)", never a fabricated parent name. hint
// surfaces parent_source (which of RFC 0003's PPID walk / RFC 0004's job link
// established the edge) on hover, where the terminal has no room for it.
function lineageParts(c) {
  const parts = [];
  const badge = activityBadge(c);
  if (badge) parts.push(badge);
  if (c.kind) parts.push(`[${c.kind}]`);
  let hint = '';
  if (c.parent_pid) {
    parts.push(c.parent_label ? `▸ spawned by ${c.parent_label}` : '▸ spawned (parent not on board)');
    if (c.parent_source) hint = 'parent link: ' + c.parent_source;
  }
  return { text: parts.join(' '), hint };
}

// cardStateBadge mirrors render.go's stateBadge. "◍ thinking" is reserved for a
// future, more granular session state no adapter distinguishes from "busy" —
// not fabricated here.
function cardStateBadge(status) {
  if (status === 'busy') return ['● running', 'badge--running'];
  if (status === 'idle') return ['◌ idle', 'badge--idle'];
  return ['◌ unknown', 'badge--unknown'];
}

// contextMetric mirrors renderContextOrFallback + renderContextLine: the bar
// and "USED/TOTAL (PCT%)" when a real token count backs the ratio, just
// "(PCT%)" when it doesn't (Cursor reads its own percentage with no matching
// token figure, so "0/0" there would be a fabricated ratio). Falls back to
// branch/dirty, then a bare dash — no adapter populates branch today, and the
// fallback chain is what keeps that a fact about today rather than a hardcoded
// assumption.
function contextMetric(c) {
  const m = el2('div', 'metric');
  m.appendChild(el2('span', 'metric-label', 'Context'));
  const body = el2('div', 'metric-body');
  if (c.has_context) {
    const meter = el2('div', 'meter');
    const fill = el2('div', 'fill');
    fill.style.width = Math.min(100, c.context_pct) + '%';
    fill.style.background = gaugeVar(c.context_pct);
    meter.appendChild(fill);
    body.appendChild(meter);
    m.appendChild(body);
    let label = pctLabel(c.context_pct);
    if (c.has_tokens) {
      const total = Math.round(c.tokens_in * 100 / c.context_pct);
      label = `${fmtTokens(c.tokens_in)}/${fmtTokens(total)} (${pctLabel(c.context_pct)})`;
    }
    m.appendChild(el2('span', 'metric-val', label));
    const spark = sparkline((history.get(c.session_id) || {}).ctx, 52, 16, gaugeVar(c.context_pct));
    if (spark) m.appendChild(spark);
  } else if (c.branch) {
    m.appendChild(body);
    m.appendChild(el2('span', 'metric-val', c.branch + (c.dirty ? '*' : '')));
  } else {
    m.appendChild(body);
    m.appendChild(dashSpan());
  }
  return m;
}

// tokensMetric mirrors the terminal gutter's fallback chain exactly: this
// session's OWN transcript reading first (has_tokens), then — and only then —
// the delegated tree's Σ, which is a different number about different work and
// is labelled as such so the two can never be read as one. Neither, and it's a
// dash.
function tokensMetric(c) {
  const m = el2('div', 'metric');
  if (c.has_tokens) {
    m.appendChild(el2('span', 'metric-label', 'Tokens'));
    const body = el2('div', 'metric-body');
    const tok = el2('div', 'tok');
    tok.appendChild(el2('span', 'in', `IN ↑ ${fmtTokens(c.tokens_in)}`));
    tok.appendChild(el2('span', 'out', `OUT ↓ ${fmtTokens(c.tokens_out)}`));
    body.appendChild(tok);
    m.appendChild(body);
    const spark = sparkline((history.get(c.session_id) || {}).tok, 52, 16, 'var(--tok-in)');
    if (spark) m.appendChild(spark);
    return m;
  }
  if (c.tree_source && c.tree_agents) {
    // Arrows only, matching treeSummaryRow — see the reasoning there. The label
    // names the owning session for a borrowed tree, so this column never shows
    // someone else's work unattributed.
    const label = c.tree_source === 'linked'
      ? 'Σ ' + shortSessionID(c.tree_session_id) : 'Σ tree';
    m.appendChild(el2('span', 'metric-label', 'Tokens'));
    const body = el2('div', 'metric-body');
    body.appendChild(dashSpan());
    m.appendChild(body);
    const tree = el2('span', 'metric-val metric-val--dim', `${label} ${c.has_tree_burn ? '↑ ↓' : DASH}`);
    m.appendChild(tree);
    return m;
  }
  m.appendChild(el2('span', 'metric-label', 'Tokens'));
  m.appendChild(el2('div', 'metric-body'));
  m.appendChild(dashSpan());
  return m;
}

// usageText mirrors renderExpanded: 5h/7d rate limits + the process summary.
// Cost is deliberately NOT shown, same as the terminal: on this adapter's
// actual source the cost-day mechanism is dead, so it only ever rendered
// "$0.00 · $0.00" — dead weight, not a reading. has_cost is the gate; a null
// limit means the tool reported no limit at all, while a present 0 is a real
// reading, which is why each is checked for null and not for truthiness.
function usageText(c) {
  if (!c.has_cost) return 'usage: ' + DASH;
  const l5 = c.limit_five_hour != null ? Math.round(c.limit_five_hour) + '%' : DASH;
  const l7 = c.limit_weekly != null ? Math.round(c.limit_weekly) + '%' : DASH;
  // proc_count 0 gates proc_cpu_sum: no process was attributed to this card, so
  // there is no CPU figure to state.
  const procs = c.proc_count > 0
    ? `${c.proc_count} procs, ${Math.round(c.proc_cpu_sum)}% CPU summed` : DASH;
  return `5h ${l5} · 7d ${l7} · ${procs}`;
}

// ---- history bookkeeping ------------------------------------------------

function recordHistory(cs) {
  const live = new Set();
  for (const c of cs) {
    live.add(c.session_id);
    let h = history.get(c.session_id);
    if (!h) { h = { ctx: [], tok: [] }; history.set(c.session_id, h); }
    if (c.has_context) { h.ctx.push(c.context_pct); if (h.ctx.length > MAX_SPARK) h.ctx.shift(); }
    if (c.has_tokens) { h.tok.push(c.tokens_in + c.tokens_out); if (h.tok.length > MAX_SPARK) h.tok.shift(); }
  }
  // Forget sessions that have left the board, so neither map grows forever.
  for (const id of history.keys()) if (!live.has(id)) history.delete(id);
  for (const id of expanded) if (!live.has(id)) expanded.delete(id);
}

// ---- top-level render ---------------------------------------------------

function render() {
  if (!lastPayload) return;
  const p = lastPayload;

  populateToolFilter(p);

  // Cards are painted IN THE ORDER RECEIVED. The server ran
  // BuildCards → Sort → NestByParent, which emits every parent immediately
  // before its children with depth set; re-sorting them here — even "just the
  // roots" — would detach children from parents. Ordering is a request
  // parameter (?sort=), not a client transform: see viewQuery().
  const cs = p.cards || [];
  recordHistory(cs);

  el.board.classList.toggle('board--list', layout === 'list');
  el.board.classList.toggle('board--grid', layout === 'grid');
  el.board.replaceChildren();
  if (cs.length === 0) {
    el.empty.hidden = false;
  } else {
    el.empty.hidden = true;
    for (const c of cs) el.board.appendChild(renderCard(c));
  }

  renderFooter(p);

  if (showRaw) el.raw.textContent = JSON.stringify(p, null, 2);
}

function populateToolFilter(p) {
  // p.tools is the whole snapshot's tool list, unaffected by ?tool=, so the
  // selector never loses the options that would let you get back out of a
  // filter.
  const tools = [...new Set((p.tools || []).map(t => t.tool))].sort();
  const cur = el.filterTool.value;
  const want = ['', ...tools];
  const have = [...el.filterTool.options].map(o => o.value);
  if (want.join('|') === have.join('|')) return; // unchanged, keep selection
  el.filterTool.replaceChildren();
  el.filterTool.appendChild(new Option('all', ''));
  for (const t of tools) el.filterTool.appendChild(new Option(friendlyTool(t), t));
  el.filterTool.value = want.includes(cur) ? cur : '';
}

// renderFooter mirrors panes/system.RenderFooter, including the AI-vs-system
// segmentation — which is the sole reason `processes` is still in the payload,
// since no card carries mem_mb. It is NOT a join input: per-card process
// attribution already arrived resolved as proc_count/proc_cpu_sum and is never
// recomputed from this list.
function renderFooter(p) {
  el.warming.hidden = !p.warming;
  const sys = p.system || {};
  const procs = p.processes || [];

  const cores = sys.per_core_cpu_pct || [];
  const cpuAvg = cores.length ? cores.reduce((a, b) => a + b, 0) / cores.length : 0;
  setMeter(el.sysCpu, cpuAvg, gaugeVar(cpuAvg));
  if (cores.length) {
    const agentCPU = procs.reduce((a, pr) => a + (pr.cpu_pct || 0), 0);
    el.sysCpuVal.textContent =
      `${Math.round(cpuAvg)}% · ${cores.length} cores · agents ${Math.round(agentCPU / cores.length)}% of system`;
  } else {
    // No per-core sample means no baseline at all — not "0%".
    el.sysCpuVal.textContent = DASH;
  }

  if (sys.mem_total_mb > 0) {
    const memPct = (sys.mem_used_mb / sys.mem_total_mb) * 100;
    const agentMem = procs.reduce((a, pr) => a + (pr.mem_mb || 0), 0);
    setSegMeter(el.sysMem, memPct, (agentMem / sys.mem_total_mb) * 100);
    el.sysMemVal.textContent =
      `${fmtMB(sys.mem_used_mb)}/${fmtMB(sys.mem_total_mb)} (${Math.round(memPct)}%) · AI ${fmtMB(agentMem)}`;
  } else {
    setSegMeter(el.sysMem, 0, 0);
    el.sysMemVal.textContent = DASH;
  }

  el.sysNetVal.textContent = (sys.net_up_bps != null)
    ? `↑ ${fmtBps(sys.net_up_bps)}  ↓ ${fmtBps(sys.net_down_bps)}` : DASH;

  el.sysTime.textContent = p.taken_at ? new Date(p.taken_at).toLocaleTimeString() : DASH;
}

function setMeter(meter, pct, color) {
  let fill = meter.querySelector('.fill');
  if (!fill) { fill = el2('div', 'fill'); meter.appendChild(fill); }
  fill.style.width = clampPct(pct) + '%';
  fill.style.background = color;
}
// setSegMeter draws the used-memory fill with the agent-attributable slice
// highlighted INSIDE it — one bar with a sub-segment, exactly like
// widgets.SegmentedBar, not two bars side by side.
function setSegMeter(meter, totalPct, aiPct) {
  let sysFill = meter.querySelector('.fill--sys');
  let aiFill = meter.querySelector('.fill--ai');
  if (!sysFill) { sysFill = el2('div', 'fill fill--sys'); meter.appendChild(sysFill); }
  if (!aiFill) { aiFill = el2('div', 'fill fill--ai'); meter.appendChild(aiFill); }
  sysFill.style.width = clampPct(totalPct) + '%';
  aiFill.style.width = clampPct(Math.min(aiPct, totalPct)) + '%';
}
function clampPct(p) { return Math.min(100, Math.max(0, p || 0)); }
function fmtMB(mb) {
  if (mb >= 1024) return (mb / 1024).toFixed(1) + 'G';
  return Math.round(mb) + 'M';
}
function fmtBps(bps) {
  if (bps >= 1e6) return (bps / 1e6).toFixed(1) + ' MB/s';
  if (bps >= 1e3) return (bps / 1e3).toFixed(0) + ' kB/s';
  return Math.round(bps) + ' B/s';
}

// ---- wiring -------------------------------------------------------------

function applyLayoutButton() {
  el.toggleLayout.textContent = layout === 'list' ? '▤ list' : '▦ grid';
  el.toggleLayout.setAttribute('aria-pressed', String(layout === 'list'));
}
applyLayoutButton();

// Tool filter and sort are SERVER parameters, so changing either has to redo
// the stream subscription — there is nothing to re-derive locally.
//
// The filter has to happen where the join happens: BuildCards(snap, "codex") is
// not the same as filtering the output of BuildCards(snap, ""), because the
// "representative session" that absorbs a tool's unattributable processes is
// elected among the FILTERED sessions. Filtering here would print process
// counts and CPU sums the terminal never shows — the exact bug this refactor
// exists to kill. Sort is a parameter for the parallel reason: NestByParent
// needs parent-before-child, and re-implementing group-aware ordering in JS
// would rebuild the duplicated-logic class of bug from the other end.
el.filterTool.addEventListener('change', reconnect);
el.sortCol.addEventListener('change', reconnect);

// Layout and raw JSON are pure presentation — no round trip.
el.toggleLayout.addEventListener('click', () => {
  layout = layout === 'grid' ? 'list' : 'grid';
  localStorage.setItem('aitop.layout', layout);
  applyLayoutButton();
  render();
});
el.toggleRaw.addEventListener('click', () => {
  showRaw = !showRaw;
  el.toggleRaw.setAttribute('aria-pressed', String(showRaw));
  el.raw.hidden = !showRaw;
  if (showRaw && lastPayload) el.raw.textContent = JSON.stringify(lastPayload, null, 2);
});

function setConn(state, text) {
  el.conn.className = 'conn conn--' + state;
  el.conn.textContent = text;
}

function viewQuery() {
  const q = new URLSearchParams();
  if (el.filterTool.value) q.set('tool', el.filterTool.value);
  q.set('sort', el.sortCol.value);
  return q.toString();
}

let es = null;

function connect() {
  es = new EventSource('/api/stream?' + viewQuery());
  es.onopen = () => setConn('ok', '● live');
  es.onmessage = (ev) => {
    let p;
    try { p = JSON.parse(ev.data); } catch { return; }
    lastPayload = p;
    el.sysTime.classList.remove('sys-val--stale');
    render();
  };
  es.onerror = () => {
    // EventSource auto-reconnects; say so, and mark the timestamp stale so the
    // board on screen is not mistaken for a current reading. Nothing is
    // cleared: the last real tick is still the last real tick.
    setConn('down', '● reconnecting');
    el.sysTime.classList.add('sys-val--stale');
  };
}

function reconnect() {
  if (es) es.close();
  setConn('wait', '● connecting');
  connect();
}

connect();
