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

/* ---------- forecast tab ---------- */
function verdict(f) {
  const reset = whenExact(f.windowEnd);
  const left = span(f.windowEnd - nowS());
  const used = `You've used ${pct(f.pct)} of this week.`;
  switch (f.status) {
    case "exhausted":
      return { cls: "exhausted", flag: "Limit reached", head: `Your weekly usage is used up until ${reset}.`, sub: `That's ${left} from now. Extra usage, if your plan has it, may still apply.` };
    case "over": {
      const short = f.windowEnd - f.runoutLikely;
      let range = "";
      if (f.runoutEarly && f.runoutLate && f.runoutLate - f.runoutEarly > 2 * HOUR) range = ` The likely range runs from ${whenRough(f.runoutEarly)} to ${whenRough(f.runoutLate)}.`;
      else if (f.runoutEarly && !f.runoutLate) range = ` It could come as early as ${whenRough(f.runoutEarly)}, or you could just reach the reset.`;
      return { cls: "over", flag: "On course to run out", head: `At this pace you'll run out ${whenRough(f.runoutLikely)}, ${roughSpan(short)} before the reset.`, sub: `${used}${range} Usage resets ${reset}.` };
    }
    case "tight":
      return { cls: "tight", flag: "Close to the limit", head: `It'll be close: you're heading for about ${pct(Math.min(f.finalLikely, 100))} by the reset.`, sub: `${used} It resets ${reset}, in ${left}. Heavier days than usual could use it up first.` };
    case "safe":
      return { cls: "safe", flag: "On course to last", head: `You're on course to finish the week around ${pct(f.finalLikely)}.`, sub: `${used} It resets ${reset}, in ${left}, with about ${pct(100 - f.finalLikely)} to spare.` };
    case "early":
      return { cls: "neutral", flag: "New week", head: `This week has only just started. ${pct(f.pct)} used so far.`, sub: `A forecast appears after a few hours of use. Usage resets ${reset}.` };
    default:
      return { cls: "neutral", flag: "Waiting for data", head: "No usage reading yet.", sub: S.check.error ? "See the message above." : `The first check runs by itself and uses none of your usage. Usage resets ${reset}.` };
  }
}

function confidenceText(f) {
  if (f.status === "exhausted" || f.status === "nodata" || f.status === "early") return "";
  const basis = { history: "your last few weeks of activity", recent: "your recent activity", flat: "steady use, because there's no local activity history yet" }[f.shapeSource];
  const label = { high: "High confidence", medium: "Medium confidence", low: "Low confidence" }[f.confidence];
  return `${label}. Assumes your usual hours, learned from ${basis}.`;
}

function renderForecast() {
  const f = S.forecast;
  const v = verdict(f);
  const mustKeepOpen = $("tab-forecast").querySelector("details.table-view")?.open;
  const readouts = [];
  if (f.status !== "nodata") {
    const delta = f.paceDelta;
    readouts.push(`<div><div class="big">${Math.abs(Math.round(delta))}<small>points ${delta >= 0 ? "ahead of" : "behind"}</small></div><div class="what">an even pace, which would be ${pct(f.evenPace)} by now</div></div>`);
    if (f.pct < 100) readouts.push(`<div><div class="big">${f.perDayBudget.toFixed(1)}<small>points a day</small></div><div class="what">is what you can use and still reach the reset</div></div>`);
    if (f.hasRecent) readouts.push(`<div><div class="big">${f.last24h.toFixed(1)}<small>points</small></div><div class="what">used in the last 24 hours</div></div>`);
    if (S.stats.tokensLeft > 0 && f.pct < 100) readouts.push(`<div><div class="big">~${tokens(S.stats.tokensLeft)}<small>tokens left</small></div><div class="what">estimated from this week's Claude Code use</div></div>`);
  }
  const canWhatIf = f.k > 0 && f.pct < 100;
  $("tab-forecast").innerHTML = `
    <div class="verdict">
      <div class="flag ${v.cls}">${ICONS[v.cls] || ICONS.neutral}${esc(v.flag)}</div>
      <h1>${esc(v.head)}</h1>
      <p class="sub">${esc(v.sub)} ${esc(confidenceText(f))}</p>
    </div>
    <div class="runway" id="runway"></div>
    <div class="legend" id="runway-legend"></div>
    <details class="table-view"${mustKeepOpen ? " open" : ""}><summary>See these numbers as a table</summary>${runwayTable(f)}</details>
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

function runwayTable(f) {
  const rows = S.stats.days.map((d) => {
    const end = d.end;
    const measured = !d.future ? (end <= nowS() ? valueAt(f.curve || [], end) : f.pct) : null;
    const proj = d.future || d.today ? valueAt(f.likely || [], Math.min(end, f.windowEnd)) : null;
    return `<tr><td>${new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" })}</td>
      <td class="num">${measured === null ? "" : pct(measured)}</td>
      <td class="num">${proj === null || !f.likely ? "" : pct(proj)}</td>
      <td class="num">${pct(100 * (end - f.windowStart) / (f.windowEnd - f.windowStart))}</td></tr>`;
  }).join("");
  return `<table class="data"><thead><tr><th>Day ending</th><th class="num">Used</th><th class="num">Forecast</th><th class="num">Even pace</th></tr></thead><tbody>${rows}</tbody></table>`;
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
  const w = whatIfCurve(f, whatIf / 100);
  $("whatif-out").textContent = whatIf === 100 ? "as usual" : `${whatIf}% as much`;
  let text;
  if (whatIf === 0) text = `You'd stay at ${pct(f.pct)} until the reset.`;
  else if (w.runout) text = `You'd run out ${whenRough(w.runout)}, ${roughSpan(f.windowEnd - w.runout)} before the reset.`;
  else text = `You'd finish the week around ${pct(w.final)}, with about ${pct(100 - w.final)} to spare.`;
  $("whatif-text").textContent = text;
}

function metersHTML() {
  const L = S.limits;
  const row = (name, l, extra) => {
    const reset = l.resetsAt ? `resets ${l.resetsAt - nowS() < DAY ? clock(l.resetsAt) : whenExact(l.resetsAt)}` : "";
    return `<div class="meter-row"><span class="label">${esc(name)}</span>
      <div class="bar" role="img" aria-label="${esc(name)} ${pct(l.pct)} used"><i style="width:${Math.min(100, l.pct)}%"></i>${extra || ""}</div>
      <span class="detail">${pct(l.pct)} used${reset ? `, ${esc(reset)}` : ""}</span></div>`;
  };
  const out = [];
  if (L.week) out.push(row("This week", L.week, `<b style="left:${Math.min(100, S.forecast.evenPace)}%" title="Even pace"></b>`));
  if (L.session) out.push(row("5-hour session", L.session));
  for (const n of L.scoped) out.push(row(`${n.name} this week`, n));
  if (L.extra && L.extra.enabled) {
    const money = (v) => (v == null ? "?" : new Intl.NumberFormat("en-US", { style: "currency", currency: L.extra.currency || "USD" }).format(v / 100));
    const p = L.extra.pct ?? (L.extra.limit ? 100 * (L.extra.used || 0) / L.extra.limit : 0);
    out.push(`<div class="meter-row"><span class="label">Extra usage</span><div class="bar"><i style="width:${Math.min(100, p)}%"></i></div><span class="detail">${money(L.extra.used)} of ${money(L.extra.limit)} this month</span></div>`);
  }
  return out.join("");
}

/* The runway: one chart, one axis. Time runs to the reset wall on the right, the
   weekly limit is the ceiling. The question it answers is which one you hit first. */
function drawRunway() {
  const host = $("runway");
  if (!host || !S) return;
  const f = S.forecast;
  const W = Math.max(host.clientWidth, 320);
  const H = Math.round(Math.max(230, Math.min(W * 0.38, 340)));
  const m = { l: 42, r: 14, t: 22, b: 26 };
  const x = (t) => m.l + (W - m.l - m.r) * (t - f.windowStart) / (f.windowEnd - f.windowStart);
  const y = (p) => m.t + (H - m.t - m.b) * (1 - p / 100);
  const line = (pts) => pts.map((q, i) => `${i ? "L" : "M"}${x(q.t).toFixed(1)} ${y(q.p).toFixed(1)}`).join("");
  let o = `<svg viewBox="0 0 ${W} ${H}" width="${W}" height="${H}" role="img" aria-label="Weekly usage so far and forecast until the reset">`;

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
      const label = new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short" });
      o += `<text class="tick${d.today ? " strong" : ""}" x="${x((d.t + d.end) / 2)}" y="${H - 7}" text-anchor="middle">${label}</text>`;
    }
  }

  // ceiling and reset wall: the two things the curve can hit
  o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(100)}" y2="${y(100)}" stroke="var(--ink)" stroke-width="1.5"/>`;
  o += `<text class="tick strong" x="${m.l - 8}" y="${y(100) + 4}" text-anchor="end">100%</text>`;
  o += `<text class="tick strong" x="${m.l + 4}" y="${y(100) - 7}">Weekly limit</text>`;
  o += `<line x1="${x(f.windowEnd)}" x2="${x(f.windowEnd)}" y1="${y(100)}" y2="${y(0)}" stroke="var(--ink)" stroke-width="1.5"/>`;
  o += `<text class="tick strong" x="${x(f.windowEnd) - 2}" y="${y(100) - 7}" text-anchor="end">Resets ${esc(new Date(f.windowEnd * 1000).toLocaleDateString("en-US", { weekday: "short" }))} ${esc(clock(f.windowEnd))}</text>`;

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
  if (f.likely && f.likely.length) o += `<path d="${line(f.likely)}" fill="none" stroke="var(--series-1)" stroke-width="2" stroke-dasharray="6 4"/>`;
  let wi = null;
  if (whatIf !== 100 && f.k > 0 && f.pct < 100) {
    wi = whatIfCurve(f, whatIf / 100);
    o += `<path d="${line(wi.pts)}" fill="none" stroke="var(--series-2)" stroke-width="2" stroke-dasharray="6 4"/>`;
  }
  if (curve.length) {
    o += `<path d="${line(curve)}" fill="none" stroke="var(--series-1)" stroke-width="2" stroke-linejoin="round"/>`;
    const nx = x(f.now), ny = y(f.pct);
    o += `<circle cx="${nx}" cy="${ny}" r="5" fill="var(--series-1)" stroke="var(--plane)" stroke-width="2"/>`;
    const right = nx < W - 110;
    o += `<text class="tick strong" x="${nx + (right ? 10 : -10)}" y="${ny - 8}" text-anchor="${right ? "start" : "end"}">Now, ${pct(f.pct)}</text>`;
  }
  // where the forecast meets the ceiling
  if (f.runoutLikely) {
    const rx = x(f.runoutLikely);
    o += `<circle cx="${rx}" cy="${y(100)}" r="5.5" fill="var(--critical)" stroke="var(--plane)" stroke-width="2"/>`;
    const anchor = rx > W - 130 ? "end" : rx < 150 ? "start" : "middle";
    o += `<text class="tick crit" x="${rx}" y="${y(100) + 20}" text-anchor="${anchor}">Runs out ${esc(new Date(f.runoutLikely * 1000).toLocaleDateString("en-US", { weekday: "short" }))} ${esc(clock(Math.round(f.runoutLikely / HOUR) * HOUR))}</text>`;
  } else if (f.likely && f.likely.length && f.status !== "exhausted") {
    const yy = y(Math.min(f.finalLikely, 100));
    o += `<circle cx="${x(f.windowEnd)}" cy="${yy}" r="4" fill="var(--series-1)" stroke="var(--plane)" stroke-width="2"/>`;
    o += `<text class="tick strong" x="${x(f.windowEnd) - 9}" y="${yy + 18}" text-anchor="end">About ${pct(f.finalLikely)}</text>`;
  }
  o += `<line id="cross" x1="0" x2="0" y1="${y(100)}" y2="${y(0)}" stroke="var(--ink-2)" stroke-width="1" visibility="hidden"/>`;
  o += `<rect id="hit" x="${m.l}" y="${m.t}" width="${W - m.l - m.r}" height="${H - m.t - m.b}" fill="transparent" tabindex="0" aria-label="Move across the chart to read values"/>`;
  o += "</svg>";
  host.innerHTML = o;

  const leg = [];
  if (curve.length) leg.push(`<span><i></i>Used${curve.some((q) => q.est) ? " (start of week estimated from local activity)" : ""}</span>`);
  if (f.likely && f.likely.length) leg.push(`<span><i class="dash"></i>Forecast</span><span><i class="area"></i>Likely range</span>`);
  if (wi) leg.push(`<span><i class="alt"></i>What-if</span>`);
  leg.push(`<span><i class="dot"></i>Even pace</span>`);
  if (f.lastWeek && f.lastWeek.length) leg.push(`<span><i class="gray"></i>Last week${f.lastWeek[0].est ? " (estimated)" : ""}</span>`);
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
    if (curve.length && t <= f.now) rows.push([pct(valueAt(curve, t)), "Used", "var(--series-1)"]);
    if (f.likely && f.likely.length && t >= f.now) {
      rows.push([pct(valueAt(f.likely, t)), "Forecast", "var(--series-1)"]);
      const lo = pct(valueAt(f.low, t)), hi = pct(valueAt(f.high, t));
      rows.push([lo === hi ? lo : `${lo} to ${hi}`, "Likely range", "var(--ink-3)"]);
    }
    if (wi && t >= f.now) rows.push([pct(valueAt(wi.pts, t)), "What-if", "var(--series-2)"]);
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

function dayBars(days) {
  const W = 480, H = 190, m = { l: 34, r: 4, t: 18, b: 24 };
  const n = days.length;
  const max = Math.max(10, ...days.map((d) => d.pct));
  const top = Math.ceil(max / 5) * 5;
  const y = (v) => m.t + (H - m.t - m.b) * (1 - v / top);
  const bw = (W - m.l - m.r) / n;
  let o = `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="Points of weekly usage per day" style="width:100%;height:auto">`;
  for (const g of [0, top / 2, top]) {
    o += `<line x1="${m.l}" x2="${W - m.r}" y1="${y(g)}" y2="${y(g)}" stroke="${g === 0 ? "var(--axis)" : "var(--grid)"}"/>`;
    o += `<text class="tick" x="${m.l - 6}" y="${y(g) + 4}" text-anchor="end">${g}</text>`;
  }
  days.forEach((d, i) => {
    const bx = m.l + i * bw + 7, width = bw - 14;
    const h = Math.max(d.pct > 0 ? 3 : 0, y(0) - y(d.pct));
    const r = Math.min(4, h);
    const path = `M${bx} ${y(0)}V${y(0) - h + r}Q${bx} ${y(0) - h} ${bx + r} ${y(0) - h}H${bx + width - r}Q${bx + width} ${y(0) - h} ${bx + width} ${y(0) - h + r}V${y(0)}Z`;
    const name = new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short", month: "short", day: "numeric" });
    const tip = d.future ? `${name}: still to come` : `${name}: ${d.pct.toFixed(1)} points${d.pctEst ? " (estimated)" : ""}, ${tokens(d.tokens)} tokens, ${d.requests} responses`;
    o += `<g class="barhit" tabindex="0" data-tip="${esc(tip)}"><rect class="hit" x="${m.l + i * bw}" y="${m.t}" width="${bw}" height="${H - m.t - m.b}" fill="transparent"/>`;
    if (h > 0) o += `<path class="mark" d="${path}" fill="var(--series-1)"/>`;
    if (d.pct >= 0.5) o += `<text class="tick" x="${bx + width / 2}" y="${y(0) - h - 5}" text-anchor="middle">${d.pct.toFixed(d.pct < 10 ? 1 : 0)}</text>`;
    const dayLabel = new Date(d.t * 1000).toLocaleDateString("en-US", { weekday: "short" });
    o += `<text class="tick${d.today ? " strong" : ""}" x="${bx + width / 2}" y="${H - 7}" text-anchor="middle">${dayLabel}</text></g>`;
  });
  return o + "</svg>";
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
    <p class="facts">${esc(facts.join(" ")) || "Statistics appear once Claude Code has been used on this PC."}</p>
    <div class="stats-grid">
      <section><h2>Points used each day</h2><p class="note">One point is 1% of your weekly limit. The reset day appears at both ends of the week.</p>${dayBars(st.days)}</section>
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
    <section><h2>Usage checks</h2><p class="note">A check asks Claude Code for your plan meters without sending a prompt, so it uses none of your usage.</p>
      <div class="field-row">Every <input id="s-active" type="number" min="1" max="120" value="${c.pollActiveMin}"> min while Claude Code is active, otherwise every <input id="s-idle" type="number" min="1" max="240" value="${c.pollIdleMin}"> min</div>
      <div class="field-row"><label for="s-claude">Claude Code program</label><input class="long" id="s-claude" spellcheck="false" value="${esc(c.claudePath)}" placeholder="${esc(S.check.claude || "Found automatically")}"></div>
    </section>
    <section><h2>Notifications</h2>
      <div class="field-row">Tell me when weekly usage passes
        ${[50, 75, 90, 95].map((n) => `<label class="check" style="margin:0"><input type="checkbox" data-alert="${n}"${has(n) ? " checked" : ""}>${n}%</label>`).join("")}
      </div>
      <label class="check"><input type="checkbox" id="s-af"${c.alertForecast ? " checked" : ""}>Tell me if I'm on course to run out before the reset</label>
      <label class="check"><input type="checkbox" id="s-as"${c.alertSession ? " checked" : ""}>Tell me when a 5-hour session is 90% used</label>
      <label class="check"><input type="checkbox" id="s-ar"${c.alertReset ? " checked" : ""}>Tell me when the week resets</label>
    </section>
    <section><h2>Window</h2>
      <label class="check"><input type="checkbox" id="s-auto"${S.autostart ? " checked" : ""}>Start with Windows, in the tray</label>
      <label class="check"><input type="checkbox" id="s-top"${c.alwaysOnTop ? " checked" : ""}>Keep this window on top</label>
      <div class="field-row">Theme <select id="s-theme">${[["system", "Match Windows"], ["light", "Light"], ["dark", "Dark"]].map(([v, l]) => `<option value="${v}"${v === c.theme ? " selected" : ""}>${l}</option>`).join("")}</select></div>
      <div class="field-row"><button class="primary" id="s-save">Save settings</button><span class="note" id="s-note" style="margin:0"></span></div>
    </section>
    <section class="privacy"><h2>How this stays free of usage</h2>
      <p>The only thing that sends anything to Claude is the chat box, when you press Send. Checks use Claude Code's own usage command and stop automatically if Claude Code ever reports model activity during one.</p>
      <p>This app never reads your Claude password or sign-in tokens. Statistics read token counts from Claude Code's history on this PC, and nothing leaves it. Your readings and chats are stored in <code>%LOCALAPPDATA%\\ClaudeUsageMonitor</code>.</p>
    </section>
    <section><div class="field-row"><button class="quiet" id="s-quit">Quit the monitor</button><span class="note" style="margin:0">Closing the window keeps it running in the tray. Version ${esc(S.version)}.</span></div></section>
  </div>`;
  $("tab-settings").addEventListener("input", () => { settingsDirty = true; }, { once: true });
  $("s-save").addEventListener("click", saveSettings);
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
    alwaysOnTop: $("s-top").checked, theme: $("s-theme").value, autostart: $("s-auto").checked,
  };
  try {
    const st = await api("/api/config", body);
    settingsDirty = false;
    setState(st);
    $("s-note").textContent = "Settings saved.";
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
  renderChrome();
  if (tab === "forecast") renderForecast();
  if (tab === "stats") renderStats();
  if (tab === "settings") renderSettings();
  renderMini();
  syncChatOptions();
}

function renderChrome() {
  const c = S.check;
  $("freshness").textContent = c.running ? "Checking..." : c.lastGood ? `Updated ${ago(c.lastGood)}` : "";
  $("refresh").disabled = c.running;
  const box = $("alert");
  let msg = "";
  if (!c.claude && c.error) msg = `${c.error}. Install it from claude.com/claude-code, or set its location in Settings. Past readings stay available.`;
  else if (c.error) msg = c.lastGood ? `The last usage check failed, so these figures are from ${ago(c.lastGood)}. ${c.error}` : `Usage check failed: ${c.error}`;
  box.textContent = msg;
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
  if (f.status === "over") t = `Runs out ${whenRough(f.runoutLikely)}.`;
  else if (f.status === "tight") t = `Close: about ${pct(Math.min(f.finalLikely, 100))} by the reset.`;
  else if (f.status === "safe") t = `Should finish around ${pct(f.finalLikely)}.`;
  else if (f.status === "exhausted") t = "Used up.";
  else if (f.status === "early") t = "New week, too early to forecast.";
  $("mini-text").textContent = `${t} Resets ${whenExact(f.windowEnd)}.`;
  const se = S.limits.session;
  $("mini-session").textContent = se ? `5-hour session ${pct(se.pct)}${se.resetsAt ? `, resets ${clock(se.resetsAt)}` : ""}` : "";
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
  if (name === "settings") { settingsDirty = false; renderSettings(); }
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

function setBusy(busy) {
  Chat.busy = busy;
  $("chat-send").disabled = busy;
  $("chat-stop").hidden = !busy;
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
  $("chat-delete").hidden = !id;
  if (!id) { renderEmptyChat(); syncChatOptions(true); return; }
  const v = await api(`/api/chat/view?id=${encodeURIComponent(id)}`);
  for (const m of v.chat.messages) { Chat.msgs.set(m.id, m); logEl().append(msgNode(m)); }
  setBusy(v.busy);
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

async function sendChat(text) {
  if (!Chat.id) {
    const c = await api("/api/chat/new", chatOptions());
    Chat.id = c.id;
    $("opt-cwd").value = c.cwd;
    $("opt-cwd").disabled = true;
    updateOptionsSummary();
  }
  await api("/api/chat/send", { id: Chat.id, text });
  refreshChatList();
}

function wireChat() {
  const input = $("chat-input");
  const autosize = () => { input.style.height = "auto"; input.style.height = `${Math.min(200, input.scrollHeight + 2)}px`; };
  input.addEventListener("input", autosize);
  input.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); $("composer").requestSubmit(); }
  });
  $("composer").addEventListener("submit", async (e) => {
    e.preventDefault();
    const text = input.value;
    if (!text.trim() || Chat.busy) return;
    input.value = "";
    autosize();
    try { await sendChat(text); }
    catch (err) { input.value = text; autosize(); addLocalError(err.message); }
  });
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
  $("compact-btn").addEventListener("click", () => setCompact(true));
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
