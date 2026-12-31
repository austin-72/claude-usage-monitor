"use strict";

const $ = (id) => document.getElementById(id);
const esc = (s) => String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
const HOUR = 3600;
const DAY = 86400;

let S = null;          // latest state from the app
let tab = "forecast";
let whatIf = 100;      // percent of forecast pace for the slider
let compact = false;
let settingsDirty = false;
let settingsNote = "";

async function api(path, body) {
  const opts = body === undefined ? {} : { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) };
  const r = await fetch(path, opts);
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || `Request failed (${r.status})`);
  return data;
}

/* ---------- formatting ---------- */
const nowS = () => (S ? S.now + Math.max(0, Date.now() / 1000 - fetchedAt) : Date.now() / 1000);
let fetchedAt = 0;

function clock(ts) {
  const d = new Date(ts * 1000);
  const m = d.getMinutes();
  return d.toLocaleTimeString("en-US", { hour: "numeric", minute: m ? "2-digit" : undefined });
}
function dayName(ts, ref) {
  const d = new Date(ts * 1000), n = new Date((ref ?? nowS()) * 1000);
  const days = Math.round((new Date(d.getFullYear(), d.getMonth(), d.getDate()) - new Date(n.getFullYear(), n.getMonth(), n.getDate())) / 864e5);
  if (days === 0) return "today";
  if (days === 1) return "tomorrow";
  if (days === -1) return "yesterday";
  if (days > 0 && days < 7) return d.toLocaleDateString("en-US", { weekday: "long" });
  return d.toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" });
}
const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1);
function whenExact(ts) { return `${dayName(ts)} at ${clock(ts)}`; }
function whenRough(ts) {
  const rounded = Math.round(ts / HOUR) * HOUR;
  return `${dayName(rounded)} around ${clock(rounded)}`;
}
function span(sec, parts = 2) {
  sec = Math.max(0, Math.round(sec));
  const d = Math.floor(sec / DAY), h = Math.floor((sec % DAY) / HOUR), m = Math.floor((sec % HOUR) / 60);
  const out = [];
  if (d) out.push(`${d} day${d === 1 ? "" : "s"}`);
  if (h) out.push(`${h} hour${h === 1 ? "" : "s"}`);
  if (m && out.length < parts && !d) out.push(`${m} minute${m === 1 ? "" : "s"}`);
  return out.slice(0, parts).join(" ") || "less than a minute";
}
// One rounded unit, for sentences: 2.75 days reads as "3 days".
function roughSpan(sec) {
  const h = Math.round(sec / HOUR);
  if (h >= 36) { const d = Math.round(sec / DAY); return `${d} days`; }
  if (h >= 1) return `${h} hour${h === 1 ? "" : "s"}`;
  const m = Math.max(1, Math.round(sec / 60));
  return `${m} minute${m === 1 ? "" : "s"}`;
}
const pct = (v) => `${Math.round(v)}%`;
function tokens(n) {
  if (n >= 1e9) return `${(n / 1e9).toFixed(1)}B`;
  if (n >= 1e6) return `${(n / 1e6).toFixed(1)}M`;
  if (n >= 1e3) return `${Math.round(n / 1e3)}k`;
  return String(n);
}
function ago(ts) {
  const s = nowS() - ts;
  if (s < 60) return "just now";
  if (s < HOUR) return `${Math.floor(s / 60)} min ago`;
  if (s < DAY) return `${Math.floor(s / HOUR)} hr ago`;
  return `${Math.floor(s / DAY)} days ago`;
}

/* ---------- status icons: status is never colour alone ---------- */
const ICONS = {
  safe: '<svg viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="7" fill="currentColor"/><path d="M4.6 8.2l2.3 2.3 4.5-4.9" fill="none" stroke="var(--plane)" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>',
  tight: '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M8 1l7.4 13.4H.6z" fill="currentColor"/><path d="M8 6v4M8 12v.4" stroke="var(--plane)" stroke-width="1.8" stroke-linecap="round"/></svg>',
  over: '<svg viewBox="0 0 16 16" aria-hidden="true"><path d="M5 1h6l4 4v6l-4 4H5l-4-4V5z" fill="currentColor"/><path d="M8 4.2v4.6M8 11.2v.4" stroke="var(--plane)" stroke-width="1.8" stroke-linecap="round"/></svg>',
  neutral: '<svg viewBox="0 0 16 16" aria-hidden="true"><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-width="2"/></svg>',
};
ICONS.exhausted = ICONS.over;

/* ---------- which limits are in play ---------- */
// Besides the overall weekly limit, a plan can have per-model limits such as
// Fable. Each has its own forecast, as a percentage of its own limit.
const scopedList = () => (S.scopedForecasts || []).filter((s) => s.forecast.status !== "nodata");
const secondary = () => scopedList().find((s) => s.name === S.secondary) || null;
const headlineScoped = () => scopedList().find((s) => s.name === S.headline) || null;

// One sentence about a limit that isn't the headline. name "" is the overall limit.
function otherLimitLine(name, g) {
  const label = name ? `${name} is at ${pct(g.pct)} of its own limit` : `Your overall limit is at ${pct(g.pct)}`;
  switch (g.status) {
    case "nodata": return "";
    case "exhausted": return name ? `${name} is used up until the reset.` : `${label}.`;
    case "over": return g.runoutLikely ? `${label} and on course to run out ${whenRough(g.runoutLikely)}.` : `${label}.`;
    case "tight":
    case "safe": return `${label}, heading for about ${pct(Math.min(g.finalLikely, 100))} by the reset.`;
    default: return `${label}.`;
  }
}

function outlook(g) {
  if (g.status === "over" && g.runoutLikely) return `runs out ${whenRough(g.runoutLikely)}`;
  if (g.status === "safe" || g.status === "tight") return `heading for about ${pct(Math.min(g.finalLikely, 100))}`;
  return "";
}

function runoutRange(g) {
  if (g.runoutEarly && g.runoutLate && g.runoutLate - g.runoutEarly > 2 * HOUR) return ` The likely range runs from ${whenRough(g.runoutEarly)} to ${whenRough(g.runoutLate)}.`;
  if (g.runoutEarly && !g.runoutLate) return ` It could come as early as ${whenRough(g.runoutEarly)}, or you could just reach the reset.`;
  return "";
}

/* ---------- forecast tab ---------- */
function overallVerdict(f) {
  const reset = whenExact(f.windowEnd);
  const left = span(f.windowEnd - nowS());
  const used = `You've used ${pct(f.pct)} of this week.`;
  switch (f.status) {
    case "exhausted":
      return { f, cls: "exhausted", flag: "Limit reached", head: `Your weekly usage is used up until ${reset}.`, sub: `That's ${left} from now. Extra usage, if your plan has it, may still apply.` };
    case "over":
      return { f, cls: "over", flag: "On course to run out", head: `At this pace you'll run out ${whenRough(f.runoutLikely)}, ${roughSpan(f.windowEnd - f.runoutLikely)} before the reset.`, sub: `${used}${runoutRange(f)} Usage resets ${reset}.` };
    case "tight":
      return { f, cls: "tight", flag: "Close to the limit", head: `It'll be close: you're heading for about ${pct(Math.min(f.finalLikely, 100))} by the reset.`, sub: `${used} It resets ${reset}, in ${left}. Heavier days than usual could use it up first.` };
    case "safe":
      return { f, cls: "safe", flag: "On course to last", head: `You're on course to finish the week around ${pct(f.finalLikely)}.`, sub: `${used} It resets ${reset}, in ${left}, with about ${pct(100 - f.finalLikely)} to spare.` };
    case "early":
      return { f, cls: "neutral", flag: "New week", head: `This week has only just started. ${pct(f.pct)} used so far.`, sub: `A forecast appears after a few hours of use. Usage resets ${reset}.` };
    default:
      return { f, cls: "neutral", flag: "Waiting for data", head: "No usage reading yet.", sub: S.check.error ? "See the message above." : `The first check runs by itself and uses none of your usage. Usage resets ${reset}.` };
  }
}

// The headline is about whichever limit you'd hit first.
function verdict() {
  const week = S.forecast;
  const hs = headlineScoped();
  if (!hs) {
    const v = overallVerdict(week);
    const extra = scopedList().map((s) => otherLimitLine(s.name, s.forecast)).filter(Boolean).join(" ");
    if (extra && week.status !== "nodata" && week.status !== "exhausted") v.sub += ` ${extra}`;
    return v;
  }
  const g = hs.forecast, name = hs.name;
  const reset = whenExact(g.windowEnd);
  const other = otherLimitLine("", week);
  if (g.status === "exhausted") {
    return { f: g, cls: "exhausted", flag: `${name} limit reached`, head: `${name} is used up until ${reset}.`, sub: `Other models still work. ${other}` };
  }
  return {
    f: g, cls: "over", flag: `${name} on course to run out`,
    head: `At this pace you'll run out of ${name} ${whenRough(g.runoutLikely)}, ${roughSpan(g.windowEnd - g.runoutLikely)} before the reset.`,
    sub: `You've used ${pct(g.pct)} of your ${name} limit.${runoutRange(g)} ${other} Usage resets ${reset}.`,
  };
}

function confidenceText(f) {
  if (f.status === "exhausted" || f.status === "nodata" || f.status === "early") return "";
  const basis = { history: "your last few weeks of activity", recent: "your recent activity", flat: "steady use, because there's no local activity history yet" }[f.shapeSource];
  const label = { high: "High confidence", medium: "Medium confidence", low: "Low confidence" }[f.confidence];
  if (S.indexing) return "Still reading your Claude Code history, so this will sharpen shortly.";
  return `${label}. Assumes your usual hours, learned from ${basis}.`;
}

// How much of a per-model limit's work would have to move for it to last.
function moveNeeded(g) {
  const growth = g.finalLikely - g.pct;
  if (growth <= 0) return 0;
  return Math.min(100, Math.max(5, Math.ceil((1 - (100 - g.pct) / growth) * 20) * 5));
}

function adviceHTML() {
  const week = S.forecast;
  if (week.status === "exhausted" || week.status === "nodata") return "";
  const blocks = [];
  for (const s of scopedList()) {
    const g = s.forecast, name = s.name;
    if (g.status === "exhausted") {
      blocks.push([`${name} is used up`, `New ${name} work has to wait until ${whenExact(g.windowEnd)} or go to another model. ${otherLimitLine("", week)}`]);
      continue;
    }
    if (g.status !== "over" || !g.runoutLikely || !(g.k > 0)) continue;
    const need = moveNeeded(g);
    let text = `Move about ${need}% of your ${name} work to another model and ${name} should last until the reset.`;
    const part = need > 55 ? 50 : need > 30 ? 25 : 0;
    if (part) {
      const w = whatIfCurve(g, 1 - part / 100);
      if (w.runout && w.runout - g.runoutLikely >= HOUR) text += ` Move ${part === 50 ? "half" : "a quarter"} and it lasts until ${whenRough(w.runout)} instead of ${whenRough(g.runoutLikely)}.`;
    }
    let overall = "Work you move still counts toward your overall limit.";
    if (week.status === "over" && week.runoutLikely && week.runoutLikely <= g.runoutLikely) overall = `Your overall limit is on course to run out first, ${whenRough(week.runoutLikely)}, and work you move still counts toward it. Moving work only helps if your total usage drops too.`;
    else if (week.status === "over" && week.runoutLikely) overall = `Work you move still counts toward your overall limit, which is on course to run out ${whenRough(week.runoutLikely)}.`;
    else if (week.status === "safe" || week.status === "tight") overall = `Work you move still counts toward your overall limit, which is heading for about ${pct(Math.min(week.finalLikely, 100))} at your current pace.`;
    blocks.push([`Make ${name} last`, `${text} ${overall}`]);
  }
  return blocks.map(([t, b]) => `<div class="advice"><strong>${esc(t)}</strong><p>${esc(b)}</p></div>`).join("");
}

function renderForecast() {
  const f = S.forecast;
  const sec = secondary();
  const v = verdict();
  const mustKeepOpen = $("tab-forecast").querySelector("details.table-view")?.open;
  const readouts = [];
  if (f.status !== "nodata") {
    const delta = f.paceDelta;
    readouts.push(`<div><div class="big">${Math.abs(Math.round(delta))}<small>points ${delta >= 0 ? "ahead of" : "behind"}</small></div><div class="what">an even pace, which would be ${pct(f.evenPace)} by now</div></div>`);
    if (f.pct < 100) readouts.push(`<div><div class="big">${f.perDayBudget.toFixed(1)}<small>points a day</small></div><div class="what">is what you can use and still reach the reset</div></div>`);
    if (f.hasRecent) readouts.push(`<div><div class="big">${f.recentEst ? "~" : ""}${f.last24h.toFixed(1)}<small>points</small></div><div class="what">used in the last 24 hours${f.recentEst ? ", estimated because the monitor wasn't running for part of it" : ""}</div></div>`);
    if (S.stats.tokensLeft > 0 && f.pct < 100) readouts.push(`<div><div class="big">~${tokens(S.stats.tokensLeft)}<small>tokens left</small></div><div class="what">estimated from this week's Claude Code use</div></div>`);
  }
  const canWhatIf = (f.k > 0 && f.pct < 100) || (sec && sec.forecast.k > 0 && sec.forecast.pct < 100);
  $("tab-forecast").innerHTML = `
    <div class="verdict">
      <div class="flag ${v.cls}">${ICONS[v.cls] || ICONS.neutral}${esc(v.flag)}</div>
      <h1>${esc(v.head)}</h1>
      <p class="sub">${esc(v.sub)} ${esc(confidenceText(v.f))}</p>
    </div>
    ${adviceHTML()}
    <div class="runway" id="runway"></div>
    <div class="legend" id="runway-legend"></div>
    <details class="table-view"${mustKeepOpen ? " open" : ""}><summary>See these numbers as a table</summary>${runwayTable(f, sec)}</details>
    <div class="readout">${readouts.join("")}</div>
    ${canWhatIf ? `<div class="whatif">
      <div class="whatif-row">
        <label for="whatif">What if you use Claude</label>
        <input id="whatif" type="range" min="0" max="250" step="10" value="${whatIf}">
        <output id="whatif-out"></output>
      </div>
      <p id="whatif-text"></p>
    </div>` : ""}
    ${S.limits.week || S.limits.session ? `<div class="meters" id="meters">${metersHTML()}</div>` : ""}`;
  drawRunway();
  if (canWhatIf) {
    $("whatif").addEventListener("input", (e) => { whatIf = +e.target.value; updateWhatIf(); drawRunway(); });
    updateWhatIf();
  }
}

const inGap = (g, t) => (g.gaps || []).some((x) => x.from < t && t < x.to);

function runwayTable(f, sec) {
  const cell = (g, d, kind) => {
    const end = d.end;
    if (kind === "used") {
      if (d.future) return "";
      return pct(end <= nowS() ? valueAt(g.curve || [], end) : g.pct) + (inGap(g, Math.min(end, nowS())) ? "*" : "");
    }
    if (!(d.future || d.today) || !g.likely || !g.likely.length) return "";
    return pct(valueAt(g.likely, Math.min(end, g.windowEnd)));
  };
  let starred = false;
  const rows = S.stats.days.map((d) => {
    const cells = [cell(f, d, "used"), cell(f, d, "forecast")];
    if (sec) cells.push(cell(sec.forecast, d, "used"), cell(sec.forecast, d, "forecast"));
    if (cells.some((c) => c.endsWith("*"))) starred = true;
    return `<tr><td>${new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" })}</td>
      ${cells.map((c) => `<td class="num">${c}</td>`).join("")}
      <td class="num">${pct(100 * (d.end - f.windowStart) / (f.windowEnd - f.windowStart))}</td></tr>`;
  }).join("");
  const heads = sec ? ["Overall used", "Overall forecast", `${esc(sec.name)} used`, `${esc(sec.name)} forecast`] : ["Used", "Forecast"];
  return `<table class="data"><thead><tr><th>Day ending</th>${heads.map((h) => `<th class="num">${h}</th>`).join("")}<th class="num">Even pace</th></tr></thead><tbody>${rows}</tbody></table>
    ${starred ? `<p class="note" style="margin-top:6px">* The monitor wasn't running at that moment, so the figure is filled in between the readings on either side.</p>` : ""}`;
}

function valueAt(pts, t) {
  if (!pts.length) return 0;
  if (t <= pts[0].t) return pts[0].p;
  for (let i = 1; i < pts.length; i++) {
    if (pts[i].t >= t) {
      const a = pts[i - 1], b = pts[i];
      return b.t === a.t ? b.p : a.p + (b.p - a.p) * (t - a.t) / (b.t - a.t);
    }
  }
  return pts[pts.length - 1].p;
}

function whatIfCurve(f, mult) {
  const out = [{ t: f.now, p: f.pct }];
  let runout = 0;
  for (let i = 1; i < f.unitsCum.length; i++) {
    const t = Math.min(f.now + i * HOUR, f.windowEnd);
    const p = f.pct + f.k * mult * f.unitsCum[i];
    if (p >= 100 && !runout) {
      const prev = out[out.length - 1];
      const prevRaw = f.pct + f.k * mult * f.unitsCum[i - 1];
      runout = prev.t + (t - prev.t) * (100 - prevRaw) / Math.max(p - prevRaw, 1e-6);
    }
    out.push({ t, p: Math.min(p, 100) });
  }
  return { pts: out, runout, final: f.pct + f.k * mult * f.unitsCum[f.unitsCum.length - 1] };
}

function updateWhatIf() {
  const f = S.forecast;
  const sec = secondary();
  $("whatif-out").textContent = whatIf === 100 ? "as usual" : `${whatIf}% as much`;
  const one = (g) => {
    if (g.pct >= 100) return "stay at the limit";
    const w = whatIfCurve(g, whatIf / 100);
    if (whatIf === 0 || !(g.k > 0)) return `stay at ${pct(g.pct)}`;
    if (w.runout) return `run out ${whenRough(w.runout)}, ${roughSpan(g.windowEnd - w.runout)} before the reset`;
    return `finish around ${pct(w.final)}`;
  };
  $("whatif-text").textContent = sec
    ? `Overall you'd ${one(f)}. On ${sec.name} you'd ${one(sec.forecast)}.`
    : `You'd ${one(f)}.`;
}

function metersHTML() {
  const L = S.limits;
  const row = (name, l, extra, detail) => {
    const reset = l.resetsAt ? `resets ${l.resetsAt - nowS() < DAY ? clock(l.resetsAt) : whenExact(l.resetsAt)}` : "";
    const tail = detail || reset;
    return `<div class="meter-row"><span class="label">${esc(name)}</span>
      <div class="bar" role="img" aria-label="${esc(name)} ${pct(l.pct)} used"><i style="width:${Math.min(100, l.pct)}%"></i>${extra || ""}</div>
      <span class="detail">${pct(l.pct)} used${tail ? `, ${esc(tail)}` : ""}</span></div>`;
  };
  const out = [];
  if (L.week) out.push(row("This week, all models", L.week, `<b style="left:${Math.min(100, S.forecast.evenPace)}%" title="Even pace"></b>`));
  if (L.session) out.push(row("5-hour session", L.session));
  for (const n of L.scoped) {
    const sf = scopedList().find((s) => s.name === n.name);
    out.push(row(`${n.name} this week`, n, "", sf ? outlook(sf.forecast) : ""));
  }
  if (L.extra && L.extra.enabled) {
    const money = (v) => (v == null ? "?" : new Intl.NumberFormat("en-US", { style: "currency", currency: L.extra.currency || "USD" }).format(v / 100));
    const p = L.extra.pct ?? (L.extra.limit ? 100 * (L.extra.used || 0) / L.extra.limit : 0);
    out.push(`<div class="meter-row"><span class="label">Extra usage</span><div class="bar"><i style="width:${Math.min(100, p)}%"></i></div><span class="detail">${money(L.extra.used)} of ${money(L.extra.limit)} this month</span></div>`);
  }
  return out.join("");
}

// Breaks a measured curve wherever the monitor wasn't running, so those
// stretches can be drawn as "not measured" instead of as a confident line.
function splitAtGaps(curve, gaps) {
  const gs = (gaps || []).slice().sort((a, b) => a.from - b.from);
  const segs = [];
  let cur = [], gi = 0;
  for (const q of curve) {
    while (gi < gs.length && q.t >= gs[gi].to) {
      cur.push({ t: gs[gi].from, p: gs[gi].pFrom });
      segs.push(cur);
      cur = [{ t: gs[gi].to, p: gs[gi].pTo }];
      gi++;
    }
    if (gi < gs.length && q.t > gs[gi].from && q.t < gs[gi].to) continue;
    cur.push(q);
  }
  segs.push(cur);
  return segs.filter((s) => s.length > 1);
}

/* The runway: one chart, one axis. Time runs to the reset wall on the right, the
   limit is the ceiling. The question it answers is which one you hit first.
   A per-model limit such as Fable is drawn as a second line: each line is a
   percentage of its own limit, so both share the same ceiling. */
function drawRunway() {
  const host = $("runway");
  if (!host || !S) return;
  const f = S.forecast;
  const secS = secondary();
  const sf = secS ? secS.forecast : null;
  const secName = secS ? secS.name : "";
  const W = Math.max(host.clientWidth, 320);
  const H = Math.round(Math.max(230, Math.min(W * 0.38, 340)));
  const m = { l: 42, r: 14, t: 22, b: 26 };
  const x = (t) => m.l + (W - m.l - m.r) * (t - f.windowStart) / (f.windowEnd - f.windowStart);
  const y = (p) => m.t + (H - m.t - m.b) * (1 - p / 100);
  const line = (pts) => pts.map((q, i) => `${i ? "L" : "M"}${x(q.t).toFixed(1)} ${y(q.p).toFixed(1)}`).join("");
  const dayShort = (t) => new Date(t * 1000).toLocaleDateString("en-US", { weekday: "short" });
  let o = `<svg viewBox="0 0 ${W} ${H}" width="${W}" height="${H}" role="img" aria-label="Usage so far and forecast until the reset">`;

  // stretches with no readings: a quiet band behind everything
  const gaps = (f.gaps || []).concat(sf ? (sf.gaps || []).filter((g) => !(f.gaps || []).some((h) => h.from === g.from && h.to === g.to)) : []);
  for (const g of gaps) o += `<rect x="${x(g.from).toFixed(1)}" y="${y(100)}" width="${Math.max(1, x(g.to) - x(g.from)).toFixed(1)}" height="${y(0) - y(100)}" fill="var(--gap)"/>`;

  for (const p of [25, 50, 75]) {
    o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(p)}" y2="${y(p)}" stroke="var(--grid)"/>`;
    o += `<text class="tick" x="${m.l - 8}" y="${y(p) + 4}" text-anchor="end">${p}%</text>`;
  }
  o += `<text class="tick" x="${m.l - 8}" y="${y(0) + 4}" text-anchor="end">0%</text>`;
  o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(0)}" y2="${y(0)}" stroke="var(--axis)"/>`;
  // Gridlines fall at midnight, so each label sits over its real calendar day.
  for (const d of S.stats.days) {
    if (d.t > f.windowStart) o += `<line x1="${x(d.t)}" x2="${x(d.t)}" y1="${y(0)}" y2="${y(100)}" stroke="var(--grid)"/>`;
    if (x(d.end) - x(d.t) >= 28) {
      o += `<text class="tick${d.today ? " strong" : ""}" x="${x((d.t + d.end) / 2)}" y="${H - 7}" text-anchor="middle">${dayShort(d.t)}</text>`;
    }
  }

  // ceiling and reset wall: the two things a curve can hit
  o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(100)}" y2="${y(100)}" stroke="var(--ink)" stroke-width="1.5"/>`;
  o += `<text class="tick strong" x="${m.l - 8}" y="${y(100) + 4}" text-anchor="end">100%</text>`;
  o += `<text class="tick strong" x="${m.l + 4}" y="${y(100) - 7}">${sf ? "Limit" : "Weekly limit"}</text>`;
  o += `<line x1="${x(f.windowEnd)}" x2="${x(f.windowEnd)}" y1="${y(100)}" y2="${y(0)}" stroke="var(--ink)" stroke-width="1.5"/>`;
  o += `<text class="tick strong" x="${x(f.windowEnd) - 2}" y="${y(100) - 7}" text-anchor="end">Resets ${esc(dayShort(f.windowEnd))} ${esc(clock(f.windowEnd))}</text>`;

  // cone between the slow and fast forecasts
  if (f.low && f.high && f.low.length > 1) {
    const top = f.high.map((q) => `${x(q.t).toFixed(1)} ${y(q.p).toFixed(1)}`);
    const bot = f.low.slice().reverse().map((q) => `${x(q.t).toFixed(1)} ${y(q.p).toFixed(1)}`);
    o += `<path d="M${top.join("L")}L${bot.join("L")}Z" fill="var(--band)"/>`;
  }
  // even pace and last week are context, so they stay grey
  o += `<line x1="${x(f.windowStart)}" y1="${y(0)}" x2="${x(f.windowEnd)}" y2="${y(100)}" stroke="var(--ink-3)" stroke-width="1.5" stroke-dasharray="2 4"/>`;
  if (f.lastWeek && f.lastWeek.length) o += `<path d="${line(f.lastWeek)}" fill="none" stroke="var(--ink-3)" stroke-width="1.5"/>`;

  const curve = f.curve || [];
  if (curve.length) {
    const end = curve[curve.length - 1];
    o += `<path d="${line(curve)}L${x(end.t).toFixed(1)} ${y(0)}L${x(curve[0].t).toFixed(1)} ${y(0)}Z" fill="var(--water)"/>`;
  }
  const measured = (g, color) => {
    let s = "";
    for (const seg of splitAtGaps(g.curve || [], g.gaps)) s += `<path d="${line(seg)}" fill="none" stroke="${color}" stroke-width="2" stroke-linejoin="round"/>`;
    for (const q of g.gaps || []) s += `<line x1="${x(q.from).toFixed(1)}" y1="${y(q.pFrom).toFixed(1)}" x2="${x(q.to).toFixed(1)}" y2="${y(q.pTo).toFixed(1)}" stroke="${color}" stroke-width="2" stroke-dasharray="0.1 6" stroke-linecap="round"/>`;
    return s;
  };
  const hasLikely = (g) => g && g.likely && g.likely.length > 0;
  if (hasLikely(sf)) o += `<path d="${line(sf.likely)}" fill="none" stroke="var(--series-2)" stroke-width="2" stroke-dasharray="6 4"/>`;
  if (hasLikely(f)) o += `<path d="${line(f.likely)}" fill="none" stroke="var(--series-1)" stroke-width="2" stroke-dasharray="6 4"/>`;

  // the what-if line follows whichever limit the headline is about
  const hs = headlineScoped();
  const wiOf = hs && sf && hs.name === secName ? sf : f;
  let wi = null;
  if (whatIf !== 100 && wiOf.k > 0 && wiOf.pct < 100) {
    wi = whatIfCurve(wiOf, whatIf / 100);
    o += `<path d="${line(wi.pts)}" fill="none" stroke="var(--series-3)" stroke-width="2" stroke-dasharray="2 3"/>`;
  }
  const wiName = wiOf === f ? (sf ? "What-if, overall" : "What-if") : `What-if, ${secName}`;

  if (sf) o += measured(sf, "var(--series-2)");
  o += measured(f, "var(--series-1)");

  // Two labels at the same x: the higher line's label goes above, the other below.
  const pair = (ya, yb, apart, together) => (yb === null || Math.abs(ya - yb) >= 20 ? apart : (ya <= yb ? together : [together[1], together[0]]));
  if (curve.length) {
    const nx = x(f.now), ny = y(f.pct);
    const sy = sf && (sf.curve || []).length ? y(sf.pct) : null;
    const [da, db] = pair(ny, sy, [-9, -9], [-9, 19]);
    // Keep clear of the run-out labels, which sit just right of "now" when a limit is nearly gone.
    const crowded = [f, sf].some((g) => g && g.runoutLikely && x(g.runoutLikely) - nx < 230);
    const right = nx < W - 130 && !crowded;
    const tx = nx + (right ? 10 : -10), anchor = right ? "start" : "end";
    if (sy !== null) {
      o += `<circle cx="${nx}" cy="${sy}" r="5" fill="var(--series-2)" stroke="var(--plane)" stroke-width="2"/>`;
      o += `<text class="tick strong" x="${tx}" y="${sy + db}" text-anchor="${anchor}">${esc(secName)} ${pct(sf.pct)}</text>`;
    }
    o += `<circle cx="${nx}" cy="${ny}" r="5" fill="var(--series-1)" stroke="var(--plane)" stroke-width="2"/>`;
    o += `<text class="tick strong" x="${tx}" y="${ny + da}" text-anchor="${anchor}">${sy !== null ? `Overall ${pct(f.pct)}` : `Now, ${pct(f.pct)}`}</text>`;
  }

  // where each forecast ends: at the ceiling, or at the reset wall
  const runLabel = (g, name, row) => {
    const dot = x(g.runoutLikely);
    // Soon after "now", the label starts to the right of the now point so the two don't overlap.
    const near = dot - x(f.now) < 230 && x(f.now) + 14 + 200 < W - m.r;
    const rx = near ? Math.max(dot, x(f.now) + 14) : dot;
    const anchor = near ? "start" : rx > W - 150 ? "end" : rx < 170 ? "start" : "middle";
    const when = `${dayShort(g.runoutLikely)} ${clock(Math.round(g.runoutLikely / HOUR) * HOUR)}`;
    return `<circle cx="${dot}" cy="${y(100)}" r="5.5" fill="var(--critical)" stroke="var(--plane)" stroke-width="2"/>
      <text class="tick crit" x="${rx}" y="${y(100) + 20 + 17 * row}" text-anchor="${anchor}">${esc(name ? `${name} runs out ${when}` : `Runs out ${when}`)}</text>`;
  };
  const bothRun = sf && sf.runoutLikely && f.runoutLikely;
  if (f.runoutLikely) o += runLabel(f, sf ? "Overall" : "", bothRun && f.runoutLikely > sf.runoutLikely ? 1 : 0);
  if (sf && sf.runoutLikely) o += runLabel(sf, secName, bothRun && sf.runoutLikely >= f.runoutLikely ? 1 : 0);
  const endsAtWall = (g) => g && !g.runoutLikely && hasLikely(g) && g.status !== "exhausted";
  const fy = endsAtWall(f) ? y(Math.min(f.finalLikely, 100)) : null;
  const sy2 = endsAtWall(sf) ? y(Math.min(sf.finalLikely, 100)) : null;
  if (fy !== null) {
    const [da] = pair(fy, sy2, [18, 18], [-9, 18]);
    o += `<circle cx="${x(f.windowEnd)}" cy="${fy}" r="4" fill="var(--series-1)" stroke="var(--plane)" stroke-width="2"/>`;
    o += `<text class="tick strong" x="${x(f.windowEnd) - 9}" y="${fy + da}" text-anchor="end">${sf ? "Overall about" : "About"} ${pct(f.finalLikely)}</text>`;
  }
  if (sy2 !== null) {
    const db = fy === null ? 18 : pair(fy, sy2, [18, 18], [-9, 18])[1];
    o += `<circle cx="${x(f.windowEnd)}" cy="${sy2}" r="4" fill="var(--series-2)" stroke="var(--plane)" stroke-width="2"/>`;
    o += `<text class="tick strong" x="${x(f.windowEnd) - 9}" y="${sy2 + db}" text-anchor="end">${esc(secName)} about ${pct(sf.finalLikely)}</text>`;
  }
  o += `<line id="cross" x1="0" x2="0" y1="${y(100)}" y2="${y(0)}" stroke="var(--ink-2)" stroke-width="1" visibility="hidden"/>`;
  o += `<rect id="hit" x="${m.l}" y="${m.t}" width="${W - m.l - m.r}" height="${H - m.t - m.b}" fill="transparent" tabindex="0" aria-label="Move across the chart to read values"/>`;
  o += "</svg>";
  host.innerHTML = o;

  const leg = [];
  const estNote = curve.some((q) => q.est) ? " (start of week estimated from local activity)" : "";
  if (curve.length) leg.push(`<span><i></i>${sf ? "Overall, all models" : "Used"}${estNote}</span>`);
  if (sf && (sf.curve || []).length) leg.push(`<span><i class="s2"></i>${esc(secName)}, share of its own limit</span>`);
  if (hasLikely(f) || hasLikely(sf)) leg.push(`<span><i class="dash${sf ? " ink" : ""}"></i>Forecast</span>`);
  if (hasLikely(f)) leg.push(`<span><i class="area"></i>Likely range${sf ? ", overall" : ""}</span>`);
  if (wi) leg.push(`<span><i class="alt"></i>${esc(wiName)}</span>`);
  leg.push(`<span><i class="dot"></i>Even pace</span>`);
  if (f.lastWeek && f.lastWeek.length) leg.push(`<span><i class="gray"></i>Last week${sf ? ", overall" : ""}${f.lastWeek[0].est ? " (estimated)" : ""}</span>`);
  if (gaps.length) leg.push(`<span><i class="area gap"></i>Not measured: the monitor wasn't running</span>`);
  $("runway-legend").innerHTML = leg.join("");

  const hit = $("hit"), cross = $("cross");
  const svg = host.querySelector("svg");
  const show = (clientX) => {
    const box = svg.getBoundingClientRect();
    const px = (clientX - box.left) * W / box.width;
    let t = f.windowStart + (px - m.l) / (W - m.l - m.r) * (f.windowEnd - f.windowStart);
    t = Math.max(f.windowStart, Math.min(f.windowEnd, Math.round(t / 1800) * 1800));
    const cx = x(t);
    cross.setAttribute("x1", cx); cross.setAttribute("x2", cx); cross.setAttribute("visibility", "visible");
    const rows = [];
    const past = (g, name, color) => {
      if (!(g.curve || []).length || t > g.now) return;
      rows.push([inGap(g, t) ? "Not measured" : pct(valueAt(g.curve, t)), name, color]);
    };
    past(f, sf ? "Overall" : "Used", "var(--series-1)");
    if (sf) past(sf, secName, "var(--series-2)");
    if (hasLikely(f) && t >= f.now) {
      rows.push([pct(valueAt(f.likely, t)), sf ? "Overall forecast" : "Forecast", "var(--series-1)"]);
      const lo = pct(valueAt(f.low, t)), hi = pct(valueAt(f.high, t));
      rows.push([lo === hi ? lo : `${lo} to ${hi}`, "Likely range", "var(--ink-3)"]);
    }
    if (hasLikely(sf) && t >= sf.now) rows.push([pct(valueAt(sf.likely, t)), `${secName} forecast`, "var(--series-2)"]);
    if (wi && t >= f.now) rows.push([pct(valueAt(wi.pts, t)), wiName, "var(--series-3)"]);
    rows.push([pct(100 * (t - f.windowStart) / (f.windowEnd - f.windowStart)), "Even pace", "var(--ink-3)"]);
    if (f.lastWeek && f.lastWeek.length) rows.push([pct(valueAt(f.lastWeek, t)), "Last week", "var(--ink-3)"]);
    const head = new Date(t * 1000).toLocaleString("en-US", { weekday: "short", hour: "numeric", minute: "2-digit" });
    const tip = $("tooltip");
    tip.textContent = "";
    const h = document.createElement("div"); h.className = "tip-head"; h.textContent = head; tip.append(h);
    for (const [val, name, color] of rows) {
      const r = document.createElement("div"); r.className = "tip-row";
      const k = document.createElement("span"); k.className = "key"; k.style.borderColor = color;
      const b = document.createElement("b"); b.textContent = val;
      r.append(k, b, document.createTextNode(` ${name}`));
      tip.append(r);
    }
    tip.hidden = false;
    const tw = tip.offsetWidth;
    tip.style.left = `${Math.min(innerWidth - tw - 8, clientX + 14 > innerWidth - tw - 8 ? clientX - tw - 14 : clientX + 14)}px`;
    tip.style.top = `${box.top + 24}px`;
  };
  hit.addEventListener("pointermove", (e) => show(e.clientX));
  hit.addEventListener("pointerleave", () => { cross.setAttribute("visibility", "hidden"); $("tooltip").hidden = true; });
  hit.addEventListener("focus", () => { const b = svg.getBoundingClientRect(); show(b.left + b.width * (m.l + (W - m.l - m.r) * (f.now - f.windowStart) / (7 * DAY)) / W); });
  hit.addEventListener("blur", () => { cross.setAttribute("visibility", "hidden"); $("tooltip").hidden = true; });
}

/* ---------- statistics tab ---------- */
function barTip(el, text) {
  const show = (x, y) => {
    const t = $("tooltip");
    t.textContent = text;
    t.hidden = false;
    t.style.left = `${Math.min(innerWidth - t.offsetWidth - 8, x + 12)}px`;
    t.style.top = `${Math.max(8, y - t.offsetHeight - 10)}px`;
  };
  el.addEventListener("pointermove", (e) => show(e.clientX, e.clientY));
  el.addEventListener("pointerleave", () => { $("tooltip").hidden = true; });
  el.addEventListener("focus", () => { const b = el.getBoundingClientRect(); show(b.left, b.top); });
  el.addEventListener("blur", () => { $("tooltip").hidden = true; });
}

// One bar per day for the overall limit and, when the plan has a per-model
// limit, a second bar beside it for that limit.
function dayBars(days, scopedName) {
  const W = 480, H = 190, m = { l: 34, r: 4, t: 18, b: 24 };
  const n = days.length;
  const max = Math.max(10, ...days.map((d) => Math.max(d.pct, scopedName ? d.scopedPct : 0)));
  const top = Math.ceil(max / 5) * 5;
  const y = (v) => m.t + (H - m.t - m.b) * (1 - v / top);
  const bw = (W - m.l - m.r) / n;
  const bar = (bx, width, v, color) => {
    const h = Math.max(v > 0 ? 3 : 0, y(0) - y(v));
    if (h <= 0) return ["", 0];
    const r = Math.min(4, h, width / 2);
    return [`<path class="mark" d="M${bx} ${y(0)}V${y(0) - h + r}Q${bx} ${y(0) - h} ${bx + r} ${y(0) - h}H${bx + width - r}Q${bx + width} ${y(0) - h} ${bx + width} ${y(0) - h + r}V${y(0)}Z" fill="${color}"/>`, h];
  };
  let o = `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="Points used per day" style="width:100%;height:auto">`;
  for (const g of [0, top / 2, top]) {
    o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(g)}" y2="${y(g)}" stroke="${g === 0 ? "var(--axis)" : "var(--grid)"}"/>`;
    o += `<text class="tick" x="${m.l - 6}" y="${y(g) + 4}" text-anchor="end">${g}</text>`;
  }
  days.forEach((d, i) => {
    const bx = m.l + i * bw + 7, width = bw - 14;
    const name = new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" });
    let tip = `${name}: still to come`;
    if (!d.future) {
      tip = `${name}: ${d.pct.toFixed(1)} points overall${d.pctEst ? " (estimated)" : ""}`;
      if (scopedName) tip += `, ${d.scopedPct.toFixed(1)} points of the ${scopedName} limit`;
      tip += `. ${tokens(d.tokens)} tokens in ${d.requests} responses`;
      if (scopedName && d.tokens > 0) tip += `, ${tokens(d.scopedTokens)} of them ${scopedName}`;
      tip += ".";
      if (d.gap) tip += " The monitor wasn't running for part of this day, so usage may belong to a neighbouring day.";
    }
    o += `<g class="barhit" tabindex="0" data-tip="${esc(tip)}"><rect class="hit" x="${m.l + i * bw}" y="${m.t}" width="${bw}" height="${H - m.t - m.b}" fill="transparent"/>`;
    if (scopedName) {
      const w2 = (width - 2) / 2;
      o += bar(bx, w2, d.pct, "var(--series-1)")[0];
      o += bar(bx + w2 + 2, w2, d.scopedPct, "var(--series-2)")[0];
    } else {
      const [path, h] = bar(bx, width, d.pct, "var(--series-1)");
      o += path;
      if (d.pct >= 0.5) o += `<text class="tick" x="${bx + width / 2}" y="${y(0) - h - 5}" text-anchor="middle">${d.pct.toFixed(d.pct < 10 ? 1 : 0)}</text>`;
    }
    const dayLabel = new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short" }) + (d.gap ? "*" : "");
    o += `<text class="tick${d.today ? " strong" : ""}" x="${bx + width / 2}" y="${H - 7}" text-anchor="middle">${dayLabel}</text></g>`;
  });
  o += "</svg>";
  const legend = scopedName ? `<div class="legend" style="margin:0 0 4px"><span><i class="sw"></i>Overall, all models</span><span><i class="sw s2"></i>${esc(scopedName)}</span></div>` : "";
  const gapNote = days.some((d) => d.gap) ? `<p class="note" style="margin:4px 0 0">* The monitor wasn't running for part of that day.</p>` : "";
  return legend + o + gapNote;
}

function heatColor(v, max) {
  if (!v || !max) return "";
  const t = Math.pow(v / max, 0.6);
  const ramp = ["#cde2fb", "#9ec5f4", "#6da7ec", "#3987e5", "#256abf", "#184f95", "#0d366b"];
  const dark = document.documentElement.matches("[data-theme=dark]") || (matchMedia("(prefers-color-scheme: dark)").matches && !document.documentElement.matches("[data-theme=light]"));
  const seq = dark ? ramp.slice().reverse() : ramp;
  return seq[Math.min(seq.length - 1, Math.floor(t * seq.length))];
}

function heatmap(st) {
  const names = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
  let o = `<div class="heat" role="img" aria-label="Claude Code tokens by weekday and hour over the last four weeks"><span></span>`;
  for (let h = 0; h < 24; h++) o += `<span class="h">${h % 6 === 0 ? (h === 0 ? "12a" : h === 12 ? "12p" : h < 12 ? `${h}a` : `${h - 12}p`) : ""}</span>`;
  names.forEach((n, d) => {
    o += `<span>${n}</span>`;
    for (let h = 0; h < 24; h++) {
      const v = st.heat[d][h];
      const c = heatColor(v, st.heatMax);
      const hour = new Date(2000, 0, 1, h).toLocaleTimeString("en-US", { hour: "numeric" });
      o += `<span class="cell" tabindex="-1" data-tip="${esc(`${n} ${hour}: ${tokens(v)} tokens`)}"${c ? ` style="background:${c}"` : ""}></span>`;
    }
  });
  return `${o}</div><div class="heat-scale">Fewer tokens <i></i> More</div>`;
}

function shareTable(rows, nameHead, opts = {}) {
  if (!rows.length) return `<p class="note">Nothing yet this week.</p>`;
  const top = Math.max(...rows.map((r) => r.share), 1);
  return `<table class="data"><thead><tr><th>${esc(nameHead)}</th><th style="width:26%">Share</th><th class="num">About</th><th class="num">Tokens</th></tr></thead><tbody>${rows.map((r) => `
    <tr><td class="name" title="${esc(opts.detail ? r.detail : r.name)}">${esc(r.name)}</td>
    <td><span class="sharebar" style="width:${(100 * r.share / top).toFixed(0)}%"></span></td>
    <td class="num">${r.estPct.toFixed(1)} pts</td><td class="num">${tokens(r.tokens)}</td></tr>`).join("")}</tbody></table>`;
}

function pastTable(past) {
  if (!past.length) return `<p class="note">Earlier weeks appear here as they finish.</p>`;
  return `<table class="data"><thead><tr><th>Week ending</th><th style="width:30%">Peak</th><th class="num"></th><th class="num">Tokens</th></tr></thead><tbody>${past.map((w) => `
    <tr><td>${new Date(w.end * 1000).toLocaleDateString("en-US", { month: "short", day: "numeric" })}</td>
    <td><span class="bar" style="display:block;height:6px"><i style="width:${Math.min(100, w.peak)}%"></i></span></td>
    <td class="num">${w.measured ? pct(w.peak) : `~${pct(w.peak)}`}${w.ranOutAt ? `, out ${esc(new Date(w.ranOutAt * 1000).toLocaleDateString("en-US", { weekday: "short" }))}` : ""}</td>
    <td class="num">${tokens(w.tokens)}</td></tr>`).join("")}</tbody></table>`;
}

function renderStats() {
  const st = S.stats, f = S.forecast;
  const facts = [];
  if (st.weekRequests) facts.push(`This week Claude Code has handled ${st.weekRequests.toLocaleString()} responses and ${tokens(st.weekTokens)} tokens.`);
  if (st.cacheShare > 0) facts.push(`${Math.round(st.cacheShare)}% of the input came from cache, which costs far less of your limit.`);
  if (st.busiestDay) facts.push(`You're busiest on ${st.busiestDay}s, peaking around ${st.busiestHour}.`);
  $("tab-stats").innerHTML = `
    <p class="facts">${S.indexing ? "Still reading your Claude Code history. These figures fill in as it goes." : esc(facts.join(" ")) || "Statistics appear once Claude Code has been used on this PC."}</p>
    <div class="stats-grid">
      <section><h2>Points used each day</h2><p class="note">${st.scopedName ? `One point is 1% of a limit. ${esc(st.scopedName)} points are a share of the ${esc(st.scopedName)} limit, so the two bars aren't the same amount of usage.` : "One point is 1% of your weekly limit."} The reset day appears at both ends of the week.</p>${dayBars(st.days, st.scopedName)}</section>
      <section><h2>When you use Claude Code</h2><p class="note">Tokens by weekday and hour, last 4 weeks.</p>${heatmap(st)}</section>
      <section><h2>By model</h2><p class="note">Split of this week's points, estimated from tokens.</p>${shareTable(st.models, "Model")}</section>
      <section><h2>By project</h2><p class="note">Hover a name for its full folder.</p>${shareTable(st.projects, "Folder", { detail: true })}</section>
      <section><h2>Biggest conversations</h2><p class="note">This week's heaviest Claude Code sessions.</p>${shareTable(st.sessions, "Folder")}</section>
      <section><h2>Past weeks</h2><p class="note">A ~ marks a week estimated from tokens, from before readings began.</p>${pastTable(st.past)}</section>
    </div>
    <p class="note" style="margin-top:22px;max-width:50em">Tokens and project splits come from Claude Code's history on this PC. Use on claude.ai or other devices counts toward your percentage but isn't in these token figures.</p>
    <div class="toolbar"><button class="quiet" id="export">Export to CSV</button><span class="note" id="export-note" style="margin:0"></span></div>`;
  $("tab-stats").querySelectorAll("[data-tip]").forEach((el) => barTip(el, el.dataset.tip));
  $("export").addEventListener("click", async () => {
    try {
      const r = await api("/api/export", {});
      $("export-note").textContent = `Saved to ${r.path}`;
    } catch (e) { $("export-note").textContent = e.message; }
  });
}

/* ---------- settings tab ---------- */
function renderSettings() {
  if (settingsDirty) return;
  const c = S.config;
  const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
  const hh = `${String(c.resetHour).padStart(2, "0")}:${String(c.resetMinute).padStart(2, "0")}`;
  const has = (n) => c.alerts.includes(n);
  const scheduleNote = S.schedule.differs && S.schedule.source === "claude"
    ? `Claude Code reports this week's reset as ${whenExact(S.schedule.resetAt)}, so the forecast uses that. Your schedule below is the fallback when no reading is available.`
    : "Used whenever Claude Code hasn't reported a reset time.";
  $("tab-settings").innerHTML = `<div class="settings">
    <section><h2>Weekly reset</h2><p class="note">${esc(scheduleNote)}</p>
      <div class="field-row">Resets every
        <select id="s-day" aria-label="Reset day">${days.map((d, i) => `<option value="${i}"${i === c.resetWeekday ? " selected" : ""}>${d}</option>`).join("")}</select>
        at <input id="s-time" type="time" value="${hh}" aria-label="Reset time" style="background:var(--raised);border:1px solid var(--hair);border-radius:6px;padding:4px 8px">
      </div></section>
    <section><h2>Usage checks</h2><p class="note">A check asks Claude Code for your plan meters without sending a prompt, so it uses none of your usage. Each one starts Claude Code for a couple of seconds.</p>
      <div class="field-row">Every <input id="s-active" type="number" min="1" max="120" value="${c.pollActiveMin}"> min while Claude Code is active, otherwise every <input id="s-idle" type="number" min="1" max="240" value="${c.pollIdleMin}"> min</div>
      <div class="field-row"><label for="s-claude">Claude Code program</label><input class="long" id="s-claude" spellcheck="false" value="${esc(c.claudePath)}" placeholder="${esc(S.check.claude || "Found automatically")}"></div>
    </section>
    <section><h2>Notifications</h2>
      <div class="field-row">Tell me when weekly usage, or a per-model limit such as Fable, passes
        ${[50, 75, 90, 95].map((n) => `<label class="check" style="margin:0"><input type="checkbox" data-alert="${n}"${has(n) ? " checked" : ""}>${n}%</label>`).join("")}
      </div>
      <label class="check"><input type="checkbox" id="s-af"${c.alertForecast ? " checked" : ""}>Tell me if I'm on course to run out before the reset</label>
      <label class="check"><input type="checkbox" id="s-as"${c.alertSession ? " checked" : ""}>Tell me when a 5-hour session is 90% used</label>
      <label class="check"><input type="checkbox" id="s-ar"${c.alertReset ? " checked" : ""}>Tell me when the week resets</label>
      <label class="check"><input type="checkbox" id="s-si"${c.alertSignIn ? " checked" : ""}>Tell me before Claude Code signs out, and when it has</label>
      <div class="field-row" style="margin-left:24px">First warning <input id="s-sidays" type="number" min="1" max="14" value="${c.signInWarnDays}" aria-label="Days of warning before Claude Code can sign out"> days before it could happen</div>
    </section>
    <section><h2>Claude Code sign-in</h2><p class="note" id="s-signin">${esc(signInNote())}</p>
      ${S.check.claude ? `<div class="field-row"><button class="quiet" id="s-login"${S.check.signingIn ? " disabled" : ""}>${S.check.signingIn ? "Signing in..." : S.signIn.state === "out" ? "Sign in to Claude" : "Sign in again"}</button><span class="note" id="s-login-note" style="margin:0">Opens Claude Code's own sign-in in a new window.</span></div>` : ""}
    </section>
    <section><h2>Chat</h2>
      <label class="check"><input type="checkbox" id="s-chat"${c.chatEnabled ? " checked" : ""}>Show the chat box</label>
      <p class="note" style="margin:4px 0 0">With this off the app only monitors, and nothing in it can use your plan. Saved conversations are kept.</p>
    </section>
    <section><h2>Window</h2>
      <label class="check"><input type="checkbox" id="s-auto"${S.autostart ? " checked" : ""}>Start with Windows, in the tray</label>
      <label class="check"><input type="checkbox" id="s-min"${c.minimizeToTray ? " checked" : ""}>Minimizing sends the window to the tray instead of the taskbar</label>
      <label class="check"><input type="checkbox" id="s-top"${c.alwaysOnTop ? " checked" : ""}>Keep this window on top</label>
      <div class="field-row">Theme <select id="s-theme">${[["system", "Match Windows"], ["light", "Light"], ["dark", "Dark"]].map(([v, l]) => `<option value="${v}"${v === c.theme ? " selected" : ""}>${l}</option>`).join("")}</select></div>
      <div class="field-row"><button class="primary" id="s-save">Save settings</button><span class="note" id="s-note" style="margin:0">${esc(settingsNote)}</span></div>
    </section>
    <section class="privacy"><h2>How this stays free of usage</h2>
      <p>The only thing that sends anything to Claude is the chat box, when you press Send. Checks use Claude Code's own usage command and stop automatically if Claude Code ever reports model activity during one.</p>
      <p>This app never reads your Claude password or sign-in tokens. It learns when your sign-in ends by asking Claude Code, which gives the date and no tokens. Statistics read token counts from Claude Code's history on this PC, and nothing leaves it. Your readings and chats are stored in <code>%LOCALAPPDATA%\\ClaudeUsageMonitor</code>.</p>
    </section>
    <section><div class="field-row"><button class="quiet" id="s-quit">Quit the monitor</button><span class="note" style="margin:0">Closing the window, or Hide to tray, keeps it running in the tray. Version ${esc(S.version)}.</span></div></section>
  </div>`;
  $("tab-settings").addEventListener("input", () => { settingsDirty = true; }, { once: true });
  $("s-save").addEventListener("click", saveSettings);
  $("s-login")?.addEventListener("click", () => startSignIn($("s-login"), (m) => { $("s-login-note").textContent = m; }));
  $("s-quit").addEventListener("click", () => api("/api/quit", {}));
}

async function saveSettings() {
  const [h, m] = $("s-time").value.split(":").map(Number);
  const body = {
    resetWeekday: +$("s-day").value, resetHour: h, resetMinute: m,
    pollActiveMin: +$("s-active").value, pollIdleMin: +$("s-idle").value,
    claudePath: $("s-claude").value.trim(),
    alerts: [...document.querySelectorAll("[data-alert]")].filter((e) => e.checked).map((e) => +e.dataset.alert),
    alertForecast: $("s-af").checked, alertSession: $("s-as").checked, alertReset: $("s-ar").checked,
    alertSignIn: $("s-si").checked, signInWarnDays: +$("s-sidays").value,
    alwaysOnTop: $("s-top").checked, minimizeToTray: $("s-min").checked, chatEnabled: $("s-chat").checked, theme: $("s-theme").value, autostart: $("s-auto").checked,
  };
  try {
    const st = await api("/api/config", body);
    settingsDirty = false;
    settingsNote = "Settings saved.";
    setState(st);
  } catch (e) {
    $("s-note").textContent = e.message;
  }
}

/* ---------- top-level render ---------- */
function setState(st) {
  S = st;
  fetchedAt = Date.now() / 1000;
  document.documentElement.toggleAttribute("data-theme", st.config.theme !== "system");
  if (st.config.theme !== "system") document.documentElement.dataset.theme = st.config.theme;
  $("demo-banner").hidden = !st.demo;
  document.body.classList.toggle("no-chat", !st.config.chatEnabled);
  if (!st.config.chatEnabled && tab === "chat") setTab("forecast");
  renderChrome();
  if (tab === "forecast") renderForecast();
  if (tab === "stats") renderStats();
  if (tab === "settings") renderSettings();
  renderMini();
  syncChatOptions();
}

/* ---------- Claude Code's own sign-in ---------- */
const dayDate = (ts) => new Date(ts * 1000).toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" });

// The banner for a sign-in that is ending; "" when there's nothing to act on.
function signInWarning() {
  const s = S.signIn || {};
  switch (s.state) {
    case "soon": return `Claude Code could sign out in ${roughSpan(s.earliest - nowS())}. Its sign-in ends between ${dayDate(s.earliest)} and ${dayDate(s.latest)}, and using it doesn't extend that. Sign in again before then to avoid an interruption.`;
    case "anytime": return `Claude Code could sign out at any time. Its sign-in ends by ${dayDate(s.latest)} at ${clock(s.latest)}. Sign in again to avoid an interruption.`;
    case "overdue": return `Claude Code's sign-in reached its end date on ${dayDate(s.latest)} and could stop working at any moment. Sign in again now.`;
    default: return "";
  }
}

function signInNote() {
  const s = S.signIn || {};
  switch (s.state) {
    case "out": return "Claude Code is signed out.";
    case "nodate": return s.hasDate
      ? "Claude Code is signed in. It reports no end date for this kind of sign-in, so there's nothing to warn you about ahead of time."
      : "Claude Code is signed in, but this version doesn't say until when. Update it to 2.1.318 or later to get a warning ahead of time.";
    case "ok": return `Claude Code is signed in. That ends between ${dayDate(s.earliest)} and ${dayDate(s.latest)}. Using it doesn't extend that, but signing in again does.`;
    case "soon": case "anytime": case "overdue": return signInWarning();
    default: return "Claude Code hasn't been asked about its sign-in yet.";
  }
}

function startSignIn(button, onError) {
  button.disabled = true;
  api("/api/login", {}).catch((e) => { onError(e.message); button.disabled = false; });
}

function renderChrome() {
  const c = S.check;
  $("freshness").textContent = c.running ? "Checking..." : c.lastGood ? `Updated ${ago(c.lastGood)}` : "";
  $("refresh").disabled = c.running;
  const box = $("alert");
  let msg = "";
  if (!c.claude && c.error) msg = `${c.error}. Install it from claude.com/claude-code, or set its location in Settings. Past readings stay available.`;
  else if (c.error) msg = c.lastGood ? `The last usage check failed, so these figures are from ${ago(c.lastGood)}. ${c.error}` : `Usage check failed: ${c.error}`;
  // A real problem comes first; an ending sign-in is only a warning.
  const warning = msg ? "" : signInWarning();
  if (warning) msg = warning;
  if (c.signingIn) msg = "Finish signing in in the window that opened. Usage is checked again as soon as it closes.";
  $("alert-text").textContent = msg;
  const login = $("login-btn");
  login.hidden = !(c.claude && (c.signedOut || c.noPlan || c.signingIn || warning));
  login.disabled = c.signingIn;
  login.textContent = c.signingIn ? "Signing in..." : warning ? "Sign in again" : "Sign in to Claude";
  box.classList.toggle("info", c.signingIn || (!!warning && S.signIn.state === "soon"));
  box.classList.toggle("warn", !c.signingIn && !!warning && S.signIn.state !== "soon");
  box.hidden = !msg;
  const wk = S.limits.week;
  const warn = $("chat-warn");
  if (wk && wk.pct >= 90) {
    warn.textContent = wk.pct >= 100 ? `Weekly usage is used up until ${whenExact(S.schedule.resetAt)}.` : `Only ${pct(100 - wk.pct)} of this week is left. Long replies can use it quickly.`;
    warn.hidden = false;
  } else warn.hidden = true;
}

function renderMini() {
  const f = S.forecast, wk = S.limits.week;
  $("mini-pct").textContent = wk ? pct(wk.pct) : "-";
  $("mini-fill").style.width = `${Math.min(100, wk ? wk.pct : 0)}%`;
  $("mini-pace").style.left = `${Math.min(100, f.evenPace)}%`;
  let t = "Waiting for the first reading.";
  const hs = headlineScoped();
  if (hs && hs.forecast.status === "exhausted") t = `${hs.name} is used up.`;
  else if (hs) t = `${hs.name} runs out ${whenRough(hs.forecast.runoutLikely)}.`;
  else if (f.status === "over") t = `Runs out ${whenRough(f.runoutLikely)}.`;
  else if (f.status === "tight") t = `Close: about ${pct(Math.min(f.finalLikely, 100))} by the reset.`;
  else if (f.status === "safe") t = `Should finish around ${pct(f.finalLikely)}.`;
  else if (f.status === "exhausted") t = "Used up.";
  else if (f.status === "early") t = "New week, too early to forecast.";
  const si = S.signIn || {};
  $("mini-text").textContent = si.state === "out"
    ? `Claude Code is signed out${S.check.lastGood ? `, so this is from ${ago(S.check.lastGood)}` : ""}.`
    : `${t} Resets ${whenExact(f.windowEnd)}.`;
  const se = S.limits.session;
  const lines = scopedList().map((s) => `${s.name} ${pct(s.forecast.pct)}`);
  if (se) lines.push(`5-hour session ${pct(se.pct)}${se.resetsAt ? `, resets ${clock(se.resetsAt)}` : ""}`);
  if (["soon", "anytime", "overdue"].includes(si.state)) lines.push(`Sign-in ends by ${dayDate(si.latest)}`);
  $("mini-session").textContent = lines.join(". ");
}

function setTab(name) {
  tab = name;
  document.querySelectorAll(".tabs button").forEach((b) => b.setAttribute("aria-selected", String(b.dataset.tab === name)));
  for (const n of ["forecast", "stats", "settings"]) $(`tab-${n}`).hidden = n !== name;
  document.body.classList.toggle("show-chat", name === "chat");
  document.querySelector(".main").scrollTop = 0;
  if (!S) return;
  if (name === "forecast") renderForecast();
  if (name === "stats") renderStats();
  if (name === "settings") { settingsDirty = false; settingsNote = ""; renderSettings(); }
}

async function setCompact(on, tellApp = true) {
  compact = on;
  document.body.classList.toggle("compact", on);
  $("mini").hidden = !on;
  if (tellApp) api("/api/window", { compact: on }).catch(() => {});
}

/* ---------- chat ---------- */
const Chat = {
  id: null, busy: false, msgs: new Map(), pending: new Map(),
};

function markdown(src) {
  const blocks = [];
  let text = String(src).replace(/```[^\n]*\n([\s\S]*?)(```|$)/g, (_, code) => {
    blocks.push(`<pre><code>${esc(code.replace(/\n$/, ""))}</code></pre>`);
    return `\u0000${blocks.length - 1}\u0000`;
  });
  const inline = (s) => esc(s)
    .replace(/`([^`\n]+)`/g, "<code>$1</code>")
    .replace(/\*\*([^*\n]+)\*\*/g, "<strong>$1</strong>")
    .replace(/(^|[^*])\*([^*\n]+)\*/g, "$1<em>$2</em>")
    .replace(/\[([^\]\n]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2">$1</a>');
  const out = [];
  let list = null, para = [];
  const flushPara = () => { if (para.length) { out.push(`<p>${para.map(inline).join("<br>")}</p>`); para = []; } };
  const flushList = () => { if (list) { out.push(`<${list.tag}>${list.items.map((i) => `<li>${inline(i)}</li>`).join("")}</${list.tag}>`); list = null; } };
  for (const line of text.split("\n")) {
    let m;
    if ((m = line.match(/^\u0000(\d+)\u0000$/))) { flushPara(); flushList(); out.push(blocks[+m[1]]); continue; }
    if (!line.trim()) { flushPara(); flushList(); continue; }
    if ((m = line.match(/^#{1,6}\s+(.*)$/))) { flushPara(); flushList(); out.push(`<h4>${inline(m[1])}</h4>`); continue; }
    if ((m = line.match(/^\s*[-*]\s+(.*)$/))) { flushPara(); if (!list || list.tag !== "ul") { flushList(); list = { tag: "ul", items: [] }; } list.items.push(m[1]); continue; }
    if ((m = line.match(/^\s*\d+[.)]\s+(.*)$/))) { flushPara(); if (!list || list.tag !== "ol") { flushList(); list = { tag: "ol", items: [] }; } list.items.push(m[1]); continue; }
    flushList();
    para.push(line);
  }
  flushPara(); flushList();
  return out.join("").replace(/\u0000(\d+)\u0000/g, (_, i) => blocks[+i]);
}

function logEl() { return $("chat-log"); }
function nearBottom() { const l = logEl(); return l.scrollHeight - l.scrollTop - l.clientHeight < 90; }
function toBottom() { const l = logEl(); l.scrollTop = l.scrollHeight; }

function renderEmptyChat() {
  const l = logEl();
  if (l.querySelector(".msg, .perm, .thinking")) { l.querySelector(".chat-empty")?.remove(); return; }
  if (l.querySelector(".chat-empty")) return;
  const d = document.createElement("div");
  d.className = "chat-empty";
  d.innerHTML = "<h3>Ask Claude Code anything</h3><p>This is Claude Code itself, working in the folder under Chat settings, with your own login. Slash commands such as /usage work too.</p>";
  l.append(d);
}

function msgNode(m) {
  let n;
  if (m.role === "tool") {
    n = document.createElement("details");
    n.className = `msg tool${m.isError ? " failed" : ""}`;
    const s = document.createElement("summary");
    const b = document.createElement("b"); b.textContent = m.tool;
    const sp = document.createElement("span"); sp.className = "sum"; sp.textContent = m.summary || "";
    s.append(b, sp);
    const pre = document.createElement("pre"); pre.textContent = m.output || "Running...";
    n.append(s, pre);
  } else {
    n = document.createElement("div");
    n.className = `msg ${m.role}`;
    if (m.role === "assistant") n.innerHTML = markdown(m.text || "");
    else n.textContent = m.text || "";
  }
  n.dataset.id = m.id;
  return n;
}

function addMessage(m) {
  const follow = nearBottom();
  Chat.msgs.set(m.id, m);
  logEl().querySelector(".chat-empty")?.remove();
  const thinking = logEl().querySelector(".thinking");
  const n = msgNode(m);
  if (thinking) logEl().insertBefore(n, thinking); else logEl().append(n);
  if (follow) toBottom();
}

const NOTE_IDLE = "Messages use your plan. Monitoring doesn't.";
const NOTE_BUSY = "Enter queues it for after this reply. Ctrl+Enter sends it now.";

function setBusy(busy) {
  Chat.busy = busy;
  $("chat-send").textContent = busy ? "Queue" : "Send";
  $("chat-send").title = busy ? "Send when this reply ends (Enter)" : "";
  $("chat-steer").hidden = !busy;
  $("chat-stop").hidden = !busy;
  $("chat-note").textContent = busy ? NOTE_BUSY : NOTE_IDLE;
  const existing = logEl().querySelector(".thinking");
  if (busy && !existing) {
    const t = document.createElement("div");
    t.className = "thinking";
    t.textContent = "Claude is working";
    logEl().append(t);
    if (nearBottom()) toBottom();
  } else if (!busy && existing) existing.remove();
  renderEmptyChat();
}

function permissionCard(p) {
  const card = document.createElement("div");
  card.className = "perm";
  card.dataset.req = p.requestId;
  const input = p.input || {};
  const answer = (decision, answers) => api("/api/chat/answer", { id: Chat.id, requestId: p.requestId, decision, answers }).catch((e) => addLocalError(e.message)).finally(() => card.remove());
  const actions = document.createElement("div");
  actions.className = "perm-actions";
  const btn = (label, cls, fn) => { const b = document.createElement("button"); b.type = "button"; b.className = cls; b.textContent = label; b.addEventListener("click", fn); actions.append(b); };

  if (p.tool === "AskUserQuestion" && Array.isArray(input.questions)) {
    const head = document.createElement("strong"); head.textContent = "Claude has a question"; card.append(head);
    const sets = [];
    input.questions.forEach((q, qi) => {
      const fs = document.createElement("fieldset");
      const lg = document.createElement("legend"); lg.textContent = q.question; fs.append(lg);
      (q.options || []).forEach((opt) => {
        const lab = document.createElement("label");
        const r = document.createElement("input");
        r.type = q.multiSelect ? "checkbox" : "radio"; r.name = `q${p.requestId}-${qi}`; r.value = opt.label;
        lab.append(r, document.createTextNode(opt.description ? `${opt.label}: ${opt.description}` : opt.label));
        fs.append(lab);
      });
      sets.push([q.question, fs]);
      card.append(fs);
    });
    btn("Send answer", "primary", () => {
      const answers = {};
      for (const [q, fs] of sets) answers[q] = [...fs.querySelectorAll("input:checked")].map((i) => i.value).join(", ");
      answer("allow", answers);
    });
    btn("Skip", "quiet", () => answer("deny"));
  } else if (p.tool === "ExitPlanMode") {
    const head = document.createElement("strong"); head.textContent = "Claude's plan is ready"; card.append(head);
    if (input.plan) { const pre = document.createElement("pre"); pre.textContent = input.plan; card.append(pre); }
    btn("Approve plan", "primary", () => answer("allow"));
    btn("Keep planning", "quiet", () => answer("deny"));
  } else {
    const head = document.createElement("strong");
    head.textContent = `Allow ${p.tool}?`;
    card.append(head);
    if (p.description) { const d = document.createElement("span"); d.textContent = p.description; card.append(d); }
    const detail = input.command || input.file_path || input.path || input.url || JSON.stringify(input, null, 2);
    const pre = document.createElement("pre"); pre.textContent = detail; card.append(pre);
    btn("Allow", "primary", () => answer("allow"));
    if (p.canAlways) btn("Always in this chat", "quiet", () => answer("always"));
    btn("Deny", "quiet", () => answer("deny"));
  }
  card.append(actions);
  return card;
}

// Messages typed while Claude works: queued ones wait in the app until the
// reply ends; waiting ones are with Claude Code until it reads them.
function renderQueue(queued, waiting) {
  const ul = $("chat-queue");
  ul.textContent = "";
  const item = (m, cls, tag, title) => {
    const li = document.createElement("li");
    li.className = cls;
    const t = document.createElement("span"); t.className = "q-tag"; t.textContent = tag; t.title = title;
    const x = document.createElement("span"); x.className = "q-text"; x.textContent = m.text; x.title = m.text;
    li.append(t, x);
    ul.append(li);
    return li;
  };
  for (const m of waiting || []) item(m, "waiting", "Sent", "Claude Code has it and reads it at its next step.");
  for (const m of queued || []) {
    const li = item(m, "queued", "Queued", "Sent when this reply ends.");
    const act = (label, action, title) => {
      const b = document.createElement("button");
      b.type = "button"; b.className = "quiet"; b.textContent = label; b.title = title;
      b.addEventListener("click", () => { b.disabled = true; api("/api/chat/queued", { id: Chat.id, msg: m.id, action }).catch((e) => addLocalError(e.message)); });
      li.append(b);
    };
    act("Send now", "send", "Claude reads it at its next step");
    act("\u2715", "remove", "Remove");
  }
  ul.hidden = !ul.children.length;
}

function restoreDraft(text) {
  const input = $("chat-input");
  input.value = input.value.trim() ? `${text}\n\n${input.value}` : text;
  input.dispatchEvent(new Event("input"));
}

function addLocalError(text) {
  addMessage({ id: `local-${Date.now()}`, role: "error", text });
}

function onChatEvent(e) {
  if (e.chat !== Chat.id) { if (e.ev === "turn") refreshChatList(); return; }
  switch (e.ev) {
    case "message": addMessage(e.message); break;
    case "delta": {
      const m = Chat.msgs.get(e.id);
      if (!m) return;
      m.text = (m.text || "") + e.text;
      const follow = nearBottom();
      const n = logEl().querySelector(`[data-id="${CSS.escape(e.id)}"]`);
      if (n) n.innerHTML = markdown(m.text);
      if (follow) toBottom();
      break;
    }
    case "tool-result": {
      const n = logEl().querySelector(`[data-id="${CSS.escape(e.id)}"]`);
      if (n) { n.querySelector("pre").textContent = e.output || "(no output)"; n.classList.toggle("failed", !!e.isError); }
      break;
    }
    case "permission": {
      const follow = nearBottom();
      const thinking = logEl().querySelector(".thinking");
      const card = permissionCard(e.permission);
      if (thinking) logEl().insertBefore(card, thinking); else logEl().append(card);
      if (follow) toBottom();
      break;
    }
    case "permission-done":
      logEl().querySelector(`[data-req="${CSS.escape(e.requestId)}"]`)?.remove();
      break;
    case "busy": setBusy(e.busy); break;
    case "queue": renderQueue(e.queued, e.waiting); break;
    case "restore": restoreDraft(e.text); break;
    case "turn": {
      refreshChatList();
      const secs = e.durationMs ? ` in ${(e.durationMs / 1000).toFixed(e.durationMs < 10000 ? 1 : 0)}s` : "";
      if (e.tokens > 0) {
        const n = document.createElement("div");
        n.className = "turn-note";
        n.textContent = `${tokens(e.tokens)} tokens${secs}. This chat: ${tokens(e.total)}.`;
        const follow = nearBottom();
        const thinking = logEl().querySelector(".thinking");
        if (thinking) logEl().insertBefore(n, thinking); else logEl().append(n);
        if (follow) toBottom();
      }
      break;
    }
  }
}

async function refreshChatList() {
  const list = await api("/api/chats").catch(() => []);
  const sel = $("chat-list");
  const current = Chat.id;
  sel.textContent = "";
  const draft = document.createElement("option");
  draft.value = ""; draft.textContent = "New chat";
  sel.append(draft);
  for (const c of list) {
    const o = document.createElement("option");
    o.value = c.id; o.textContent = c.title;
    sel.append(o);
  }
  sel.value = current && list.some((c) => c.id === current) ? current : "";
  $("chat-delete").hidden = !sel.value;
}

async function openChat(id) {
  Chat.id = id || null;
  Chat.msgs.clear();
  logEl().textContent = "";
  setBusy(false);
  renderQueue([], []);
  $("chat-delete").hidden = !id;
  if (!id) { renderEmptyChat(); syncChatOptions(true); return; }
  const v = await api(`/api/chat/view?id=${encodeURIComponent(id)}`);
  for (const m of v.chat.messages) { Chat.msgs.set(m.id, m); logEl().append(msgNode(m)); }
  setBusy(v.busy);
  renderQueue(v.queued, v.waiting);
  for (const p of v.pending) {
    const thinking = logEl().querySelector(".thinking");
    const card = permissionCard(p);
    if (thinking) logEl().insertBefore(card, thinking); else logEl().append(card);
  }
  $("opt-cwd").value = v.chat.cwd;
  $("opt-model").value = v.chat.model || "";
  $("opt-effort").value = v.chat.effort || "";
  $("opt-permission").value = v.chat.permission || "default";
  $("opt-cwd").disabled = !!v.chat.sessionId;
  updateOptionsSummary();
  renderEmptyChat();
  toBottom();
}

let optionsSynced = false;
function syncChatOptions(force) {
  if (!S) return;
  const dl = $("project-list");
  dl.textContent = "";
  for (const p of S.projects) { const o = document.createElement("option"); o.value = p; dl.append(o); }
  if (Chat.id && !force) return;
  if (optionsSynced && !force) return;
  optionsSynced = true;
  const c = S.config;
  $("opt-cwd").disabled = false;
  $("opt-cwd").value = c.chatCwd || S.projects[0] || S.home || "";
  $("opt-model").value = c.chatModel || "";
  $("opt-effort").value = c.chatEffort || "";
  $("opt-permission").value = c.chatPermission || "default";
  updateOptionsSummary();
}

function chatOptions() {
  return { id: Chat.id || "", cwd: $("opt-cwd").value.trim(), model: $("opt-model").value, effort: $("opt-effort").value, permission: $("opt-permission").value };
}

function updateOptionsSummary() {
  const o = chatOptions();
  const folder = o.cwd.split(/[\\/]/).filter(Boolean).pop() || "No folder";
  const model = $("opt-model").selectedOptions[0]?.textContent || "";
  const perm = { default: "asks first", acceptEdits: "edits allowed", plan: "plan only", bypassPermissions: "never asks" }[o.permission];
  $("chat-options-summary").textContent = `${folder}, ${model.toLowerCase()} model, ${perm}`;
}

async function sendChat(text, mode) {
  if (!Chat.id) {
    const c = await api("/api/chat/new", chatOptions());
    Chat.id = c.id;
    $("opt-cwd").value = c.cwd;
    $("opt-cwd").disabled = true;
    updateOptionsSummary();
  }
  await api("/api/chat/send", { id: Chat.id, text, mode });
  refreshChatList();
}

function wireChat() {
  const input = $("chat-input");
  const autosize = () => { input.style.height = "auto"; input.style.height = `${Math.min(200, input.scrollHeight + 2)}px`; };
  input.addEventListener("input", autosize);
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      if (e.ctrlKey || e.metaKey) submit("steer"); else submit("queue");
    }
  });
  // mode only matters while Claude is replying: queue waits for the reply to
  // end, steer reaches Claude at its next step.
  const submit = async (mode) => {
    const text = input.value;
    if (!text.trim()) return;
    input.value = "";
    autosize();
    try { await sendChat(text, mode); }
    catch (err) { input.value = text; autosize(); addLocalError(err.message); }
  };
  $("composer").addEventListener("submit", (e) => { e.preventDefault(); submit("queue"); });
  $("chat-steer").addEventListener("click", () => { submit("steer"); input.focus(); });
  $("chat-stop").addEventListener("click", () => api("/api/chat/stop", { id: Chat.id }).catch((e) => addLocalError(e.message)));
  $("chat-new").addEventListener("click", () => { openChat(null).then(refreshChatList); input.focus(); });
  $("chat-list").addEventListener("change", (e) => openChat(e.target.value).catch((err) => addLocalError(err.message)));
  $("chat-delete").addEventListener("click", async () => {
    if (!Chat.id) return;
    await api("/api/chat/delete", { id: Chat.id }).catch(() => {});
    await openChat(null);
    refreshChatList();
  });
  for (const id of ["opt-cwd", "opt-model", "opt-effort", "opt-permission"]) {
    $(id).addEventListener("change", async () => {
      updateOptionsSummary();
      if (Chat.id) await api("/api/chat/options", chatOptions()).catch((e) => addLocalError(e.message));
    });
  }
}

/* ---------- wiring ---------- */
function wire() {
  document.querySelectorAll(".tabs button").forEach((b) => b.addEventListener("click", () => setTab(b.dataset.tab)));
  $("refresh").addEventListener("click", () => {
    $("freshness").textContent = "Checking...";
    api("/api/refresh", {}).catch(() => {});
  });
  $("login-btn").addEventListener("click", () => startSignIn($("login-btn"), (m) => { $("alert-text").textContent = m; }));
  $("compact-btn").addEventListener("click", () => setCompact(true));
  $("hide-btn").addEventListener("click", () => api("/api/window", { hide: true }).catch(() => {}));
  $("mini-expand").addEventListener("click", () => setCompact(false));
  document.addEventListener("click", (e) => {
    const a = e.target.closest?.("a[href]");
    if (a && /^https?:/.test(a.href) && !a.href.startsWith(location.origin)) {
      e.preventDefault();
      api("/api/open", { url: a.href }).catch(() => {});
    }
  });
  let t;
  new ResizeObserver(() => { clearTimeout(t); t = setTimeout(() => { if (tab === "forecast" && S) drawRunway(); }, 60); }).observe(document.body);
  matchMedia("(prefers-color-scheme: dark)").addEventListener("change", () => { if (S && tab === "stats") renderStats(); });
  wireChat();

  let pending;
  const es = new EventSource("/api/events");
  es.addEventListener("state", () => { clearTimeout(pending); pending = setTimeout(loadState, 150); });
  es.addEventListener("chat", (e) => onChatEvent(JSON.parse(e.data)));
  es.addEventListener("compact", (e) => setCompact(JSON.parse(e.data), false));
  es.addEventListener("open", loadState);

  // Keep countdowns honest, and catch sleep or missed events.
  setInterval(loadState, 60000);
}

async function loadState() {
  try {
    const st = await api("/api/state");
    // Don't rebuild the page under someone using the slider or reading a tooltip.
    const active = document.activeElement;
    if (tab === "forecast" && active && active.id === "whatif") { S = st; fetchedAt = Date.now() / 1000; renderChrome(); return; }
    if (!$("tooltip").hidden && tab !== "settings") { S = st; fetchedAt = Date.now() / 1000; renderChrome(); return; }
    setState(st);
  } catch (e) {
    $("freshness").textContent = "Can't reach the monitor";
  }
}

wire();
loadState().then(() => { refreshChatList(); openChat(null); });
