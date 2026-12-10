/* hpb-live dashboard. Plain JS, no dependencies.
 * All data values are inserted with textContent (never innerHTML). */
"use strict";

// ---------- helpers ----------

function el(tag, attrs, children) {
  const e = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null || v === false) continue;
      if (k === "class") e.className = v;
      else if (k === "text") e.textContent = v;
      else if (k === "style") e.style.cssText = v; // CSSOM: allowed by the strict CSP
      else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
      else e.setAttribute(k, v === true ? "" : v);
    }
  }
  for (const c of [].concat(children || [])) {
    if (c === null || c === undefined || c === false) continue;
    e.appendChild(typeof c === "string" || typeof c === "number" ? document.createTextNode(String(c)) : c);
  }
  return e;
}

const SVGNS = "http://www.w3.org/2000/svg";
function svg(tag, attrs) {
  const e = document.createElementNS(SVGNS, tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "style") e.style.cssText = v;
    else e.setAttribute(k, v);
  }
  return e;
}

function isNum(v) { return typeof v === "number" && isFinite(v); }

function fmtNum(v, digits) {
  if (!isNum(v)) return "–";
  return v.toLocaleString("en-US", { maximumFractionDigits: digits === undefined ? 0 : digits, minimumFractionDigits: 0 });
}

function scaled(v, units, base) {
  if (!isNum(v)) return ["–", ""];
  let i = 0;
  let x = Math.abs(v);
  while (x >= base && i < units.length - 1) { x /= base; i++; }
  const sign = v < 0 ? "-" : "";
  const digits = x >= 100 || i === 0 ? 0 : x >= 10 ? 1 : 2;
  return [sign + x.toFixed(digits), units[i]];
}
const fmtBits = (v) => scaled(v, ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"], 1000);
const fmtBytes = (v) => scaled(v, ["B", "KiB", "MiB", "GiB", "TiB"], 1024);
const joinU = (p) => (p[1] ? p[0] + " " + p[1] : p[0]);

function fmtDuration(sec) {
  if (!isNum(sec) || sec < 0) return "–";
  sec = Math.floor(sec);
  const d = Math.floor(sec / 86400), h = Math.floor((sec % 86400) / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  if (d > 0) return d + "d " + h + "h";
  if (h > 0) return h + "h " + m + "m";
  if (m > 0) return m + "m " + s + "s";
  return s + "s";
}

const FORMATS = {
  count: { fmt: (v) => fmtNum(v), tick: (v) => fmtNum(v) },
  bits: { fmt: (v) => joinU(fmtBits(v)), tick: (v) => joinU(fmtBits(v)) },
  bytes: { fmt: (v) => joinU(fmtBytes(v)), tick: (v) => joinU(fmtBytes(v)) },
  pct: { fmt: (v) => (isNum(v) ? fmtNum(v, v < 10 ? 1 : 0) + " %" : "–"), tick: (v) => fmtNum(v, 1) + " %" },
  ms: { fmt: (v) => (isNum(v) ? fmtNum(v, v < 10 ? 1 : 0) + " ms" : "–"), tick: (v) => fmtNum(v) + " ms" },
  rate: { fmt: (v) => (isNum(v) ? fmtNum(v, v < 10 ? 2 : 0) + "/s" : "–"), tick: (v) => fmtNum(v, 1) + "/s" },
};

function niceStep(max, ticks) {
  const raw = max / ticks;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  const n = raw / mag;
  const step = n <= 1 ? 1 : n <= 2 ? 2 : n <= 2.5 ? 2.5 : n <= 5 ? 5 : 10;
  return step * mag;
}
function niceStepBinary(max, ticks, base) {
  // Keep byte/bit axes on round values of their display unit.
  let unit = 1;
  while (max / unit >= base) unit *= base;
  return niceStep(max / unit, ticks) * unit;
}

// ---------- line chart ----------

class LineChart {
  constructor(container, opts) {
    this.opts = opts; // {title, series:[{key,label,color}], format, minMax}
    this.data = null;
    this.card = el("div", { class: "card" });
    this.legendVals = {};
    const legend = el("div", { class: "legend" });
    for (const s of opts.series) {
      const val = el("span", { class: "val", text: "–" });
      this.legendVals[s.key] = val;
      legend.appendChild(el("span", { class: "item" }, [
        el("span", { class: "key", style: "background:" + s.color }),
        s.label, val,
      ]));
    }
    this.chartEl = el("div", { class: "chart" });
    this.tooltip = el("div", { class: "tooltip", role: "status" });
    this.chartEl.appendChild(this.tooltip);
    this.card.appendChild(el("div", { class: "card-head" }, [el("h3", { text: opts.title }), opts.note ? el("span", { class: "muted small", text: opts.note }) : null]));
    this.card.appendChild(legend);
    this.card.appendChild(this.chartEl);
    container.appendChild(this.card);
    this.svg = svg("svg", { role: "img", "aria-label": opts.title });
    this.chartEl.insertBefore(this.svg, this.tooltip);
    new ResizeObserver(() => this.render()).observe(this.chartEl);
    this.chartEl.addEventListener("pointermove", (e) => this.hover(e));
    this.chartEl.addEventListener("pointerleave", () => this.unhover());
  }

  setLoading(on) { this.chartEl.classList.toggle("loading", on); }

  setData(data, range) {
    this.data = data;
    this.range = range;
    this.render();
  }

  setCurrent(metrics) {
    const f = FORMATS[this.opts.format];
    for (const s of this.opts.series) this.legendVals[s.key].textContent = f.fmt(metrics ? metrics[s.key] : null);
  }

  render() {
    const svgEl = this.svg;
    while (svgEl.firstChild) svgEl.removeChild(svgEl.firstChild);
    const w = this.chartEl.clientWidth, h = this.chartEl.clientHeight;
    if (!w || !h) return;
    const d = this.data;
    const pad = { l: 64, r: 8, t: 8, b: 22 };
    this.geom = null;
    if (!d || !d.ts || d.ts.length === 0) {
      svgEl.appendChild(svg("line", { class: "baseline", x1: pad.l, x2: w - pad.r, y1: h - pad.b, y2: h - pad.b }));
      const t = svg("text", { class: "empty", x: w / 2, y: h / 2, "text-anchor": "middle" });
      t.textContent = "No data for this range yet";
      svgEl.appendChild(t);
      return;
    }
    const f = FORMATS[this.opts.format];
    let max = this.opts.minMax || 0;
    for (const s of this.opts.series) {
      for (const v of d.values[s.key] || []) if (isNum(v) && v > max) max = v;
    }
    if (max <= 0) max = 1;
    const ticks = 4;
    const step = this.opts.format === "bits" ? niceStepBinary(max, ticks, 1000)
      : this.opts.format === "bytes" ? niceStepBinary(max, ticks, 1024) : niceStep(max, ticks);
    const top = Math.ceil(max / step) * step;
    const x0 = d.from, x1 = d.to;
    const X = (t) => pad.l + ((t - x0) / (x1 - x0)) * (w - pad.l - pad.r);
    const Y = (v) => h - pad.b - (v / top) * (h - pad.t - pad.b);

    for (let v = 0; v <= top + step / 2; v += step) {
      const y = Math.round(Y(v)) + 0.5;
      svgEl.appendChild(svg("line", { class: v === 0 ? "baseline" : "gridline", x1: pad.l, x2: w - pad.r, y1: y, y2: y }));
      const t = svg("text", { class: "tick", x: pad.l - 8, y: y + 4, "text-anchor": "end" });
      t.textContent = f.tick(v);
      svgEl.appendChild(t);
    }
    // time ticks
    const span = x1 - x0;
    const nT = Math.max(2, Math.floor((w - pad.l) / 110));
    for (let i = 0; i <= nT; i++) {
      const t = x0 + (span * i) / nT;
      const tx = svg("text", { class: "tick", x: X(t), y: h - 4, "text-anchor": i === 0 ? "start" : i === nT ? "end" : "middle" });
      tx.textContent = fmtTime(t, span);
      svgEl.appendChild(tx);
    }
    // Lines (gaps for missing values and for holes longer than 3 steps).
    const gap = (d.step || 5) * 3;
    for (const s of this.opts.series) {
      const vals = d.values[s.key] || [];
      let path = "", prevT = null;
      for (let i = 0; i < d.ts.length; i++) {
        const v = vals[i];
        if (!isNum(v)) { prevT = null; continue; }
        const cmd = prevT === null || d.ts[i] - prevT > gap ? "M" : "L";
        path += cmd + X(d.ts[i]).toFixed(1) + "," + Y(v).toFixed(1);
        prevT = d.ts[i];
      }
      if (path) svgEl.appendChild(svg("path", { class: "line", d: path, style: "stroke:" + s.color }));
    }
    this.cross = svg("line", { class: "cross", y1: pad.t, y2: h - pad.b, visibility: "hidden" });
    svgEl.appendChild(this.cross);
    this.markers = this.opts.series.map((s) => {
      const c = svg("circle", { class: "marker", r: 4, style: "fill:" + s.color, visibility: "hidden" });
      svgEl.appendChild(c);
      return c;
    });
    this.geom = { X, Y, pad, w, h };
  }

  hover(e) {
    const d = this.data, g = this.geom;
    if (!d || !g || !d.ts.length) return;
    const rect = this.chartEl.getBoundingClientRect();
    const px = e.clientX - rect.left;
    // nearest index
    let best = 0, bestDist = Infinity;
    for (let i = 0; i < d.ts.length; i++) {
      const dist = Math.abs(g.X(d.ts[i]) - px);
      if (dist < bestDist) { bestDist = dist; best = i; }
    }
    if (bestDist > 40) { this.unhover(); return; }
    const t = d.ts[best];
    const x = g.X(t);
    this.cross.setAttribute("x1", x); this.cross.setAttribute("x2", x);
    this.cross.setAttribute("visibility", "visible");
    const f = FORMATS[this.opts.format];
    const tip = this.tooltip;
    tip.textContent = "";
    tip.appendChild(el("div", { class: "time", text: new Date(t * 1000).toLocaleString() }));
    this.opts.series.forEach((s, i) => {
      const v = (d.values[s.key] || [])[best];
      const m = this.markers[i];
      if (isNum(v)) {
        m.setAttribute("cx", x); m.setAttribute("cy", g.Y(v)); m.setAttribute("visibility", "visible");
      } else m.setAttribute("visibility", "hidden");
      const mx = (d.max && d.max[s.key]) ? d.max[s.key][best] : null;
      const extra = d.step > 5 && isNum(mx) ? " (max " + f.fmt(mx) + ")" : "";
      tip.appendChild(el("div", { class: "row" }, [
        el("span", { class: "key", style: "background:" + s.color }),
        el("strong", { text: f.fmt(v) }),
        el("span", { text: s.label + extra }),
      ]));
    });
    tip.style.display = "block";
    const tw = tip.offsetWidth;
    let left = x + 12;
    if (left + tw > g.w) left = x - tw - 12;
    tip.style.left = Math.max(0, left) + "px";
    tip.style.top = "4px";
  }

  unhover() {
    if (this.cross) this.cross.setAttribute("visibility", "hidden");
    (this.markers || []).forEach((m) => m.setAttribute("visibility", "hidden"));
    this.tooltip.style.display = "none";
  }
}

function fmtTime(t, span) {
  const d = new Date(t * 1000);
  if (span <= 2 * 86400) return d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return d.toLocaleDateString([], { month: "short", day: "numeric" });
}

// ---------- configuration of charts ----------

const C = (n) => "var(--series-" + n + ")";
const CHARTS = [
  { title: "Participants", format: "count", minMax: 4, series: [
    { key: "call_sessions", label: "In a call", color: C(1) },
    { key: "sessions", label: "Signaling sessions", color: C(2) },
  ] },
  { title: "Network traffic (HPB container)", format: "bits", series: [
    { key: "net_rx_bps", label: "Received", color: C(1) },
    { key: "net_tx_bps", label: "Sent", color: C(2) },
  ] },
  { title: "Media bitrate (Janus)", format: "bits", series: [
    { key: "janus_in_bps", label: "From publishers", color: C(1) },
    { key: "janus_out_bps", label: "To subscribers", color: C(2) },
  ] },
  { title: "Media connections", format: "count", minMax: 4, series: [
    { key: "janus_publishers", label: "Published streams", color: C(1) },
    { key: "janus_subscribers", label: "Subscriptions", color: C(2) },
  ] },
  { title: "Packet loss", format: "pct", minMax: 1, note: "average over all media connections", series: [
    { key: "janus_loss_pct", label: "Loss", color: C(1) },
  ] },
  { title: "Round trip time", format: "ms", minMax: 50, note: "RTCP, average over all media connections", series: [
    { key: "janus_rtt_ms", label: "Media RTT", color: C(1) },
    { key: "client_rtt_ms", label: "Signaling WebSocket RTT", color: C(2) },
  ] },
  { title: "CPU", format: "pct", minMax: 5, note: "100 % = one core", series: [
    { key: "cpu_janus_pct", label: "Janus", color: C(1) },
    { key: "cpu_signaling_pct", label: "Signaling", color: C(2) },
    { key: "cpu_eturnal_pct", label: "eturnal", color: C(3) },
    { key: "cpu_nats_pct", label: "NATS", color: C(4) },
  ] },
  { title: "Open file descriptors", format: "count", minMax: 10, series: [
    { key: "fd_janus", label: "Janus", color: C(1) },
    { key: "fd_signaling", label: "Signaling", color: C(2) },
    { key: "fd_eturnal", label: "eturnal", color: C(3) },
    { key: "fd_nats", label: "NATS", color: C(4) },
  ] },
  { title: "Memory (HPB processes)", format: "bytes", series: [
    { key: "rss_hpb_bytes", label: "Resident memory", color: C(1) },
  ] },
  { title: "Host", format: "pct", minMax: 10, series: [
    { key: "host_cpu_pct", label: "CPU", color: C(1) },
    { key: "host_mem_pct", label: "Memory", color: C(2) },
  ] },
];

const RANGES = [
  ["15m", 900], ["1h", 3600], ["6h", 21600], ["24h", 86400], ["7d", 604800], ["30d", 2592000], ["90d", 7776000], ["365d", 31536000],
];

// ---------- state ----------

const state = {
  range: localStorage.getItem("hpb-live-range") || "1h",
  charts: [],
  snapshot: null,
  lastUpdate: 0,
  lastSource: "",   // "stream" or "poll"
  live: { es: null, started: 0, lastEvent: 0, retryMs: 20000, polling: false, pollAt: 0 },
  expanded: new Set(),
  historyTimer: null,
};

// ---------- rendering of live data ----------

const ICONS = {
  crit: "M8 1.5 15 14H1L8 1.5Zm0 4v4m0 2v.5",
  warn: "M8 1.5 15 14H1L8 1.5Zm0 4v4m0 2v.5",
  info: "M8 1a7 7 0 1 0 0 14A7 7 0 0 0 8 1Zm0 6v4m0-6.5V5",
};
const LEVEL_LABEL = { crit: "Critical", warn: "Warning", info: "Info" };

function renderAlerts(alerts) {
  const box = document.getElementById("alerts");
  box.textContent = "";
  for (const a of alerts || []) {
    const icon = svg("svg", { class: "icon", viewBox: "0 0 16 16", "aria-hidden": "true" });
    icon.appendChild(svg("path", { d: ICONS[a.level] || ICONS.info, fill: "none", stroke: "currentColor", "stroke-width": "1.5", "stroke-linecap": "round", "stroke-linejoin": "round" }));
    box.appendChild(el("div", { class: "alert " + a.level }, [
      el("span", { class: "tag" }, [icon]),
      el("span", { class: "tag", text: LEVEL_LABEL[a.level] || a.level }),
      el("span", { text: a.message }),
    ]));
  }
}

function tile(label, valueParts, sub) {
  const value = el("div", { class: "value" });
  if (Array.isArray(valueParts)) {
    value.appendChild(document.createTextNode(valueParts[0]));
    if (valueParts[1]) value.appendChild(el("span", { class: "unit", text: valueParts[1] }));
  } else value.textContent = valueParts;
  return el("div", { class: "tile" }, [el("div", { class: "label", text: label }), value, sub ? el("div", { class: "sub", text: sub }) : null]);
}

function renderTiles(s) {
  const box = document.getElementById("tiles");
  box.textContent = "";
  const sig = s.signaling, j = s.janus, n = s.system.net, m = s.metrics;
  const byType = sig.sessions_by_type || {};
  const typeText = Object.keys(byType).sort().map((k) => byType[k] + " " + k).join(", ");
  box.appendChild(tile("In a call", sig.ok ? fmtNum(sig.call_sessions) : "–", sig.ok ? fmtNum(sig.call_rooms) + " active call" + (sig.call_rooms === 1 ? "" : "s") : "signaling unavailable"));
  box.appendChild(tile("Signaling sessions", sig.ok ? fmtNum(sig.sessions) : "–", sig.ok ? fmtNum(sig.rooms) + " room" + (sig.rooms === 1 ? "" : "s") + (typeText ? " · " + typeText : "") : ""));
  if (j.enabled) {
    box.appendChild(tile("Media streams", j.ok ? fmtNum(j.totals.publishers) : "–", j.ok ? fmtNum(j.totals.subscribers) + " subscriptions · " + fmtNum(j.totals.participants) + " publishing participants" : "Janus Admin API unavailable"));
    box.appendChild(tile("Media in", j.ok ? fmtBits(j.totals.in_bps) : "–", j.ok ? "out " + joinU(fmtBits(j.totals.out_bps)) : ""));
  }
  box.appendChild(tile("Network ↓ received", fmtBits(n.rx_bps), fmtNum(n.rx_pps) + " packets/s"));
  box.appendChild(tile("Network ↑ sent", fmtBits(n.tx_bps), fmtNum(n.tx_pps) + " packets/s"));
  if (j.enabled && j.ok) {
    const loss = j.totals.loss_pct;
    box.appendChild(tile("Packet loss", isNum(loss) ? [fmtNum(loss, loss < 10 ? 1 : 0), "%"] : "–", j.totals.bad_links ? j.totals.bad_links + " connection(s) ≥ 5 %" : "average, all connections"));
    box.appendChild(tile("Media RTT", isNum(j.totals.rtt_ms) ? [fmtNum(j.totals.rtt_ms), "ms"] : "–", isNum(j.totals.jitter_ms) ? "jitter " + fmtNum(j.totals.jitter_ms) + " ms" : ""));
    const conns = j.totals.publishers + j.totals.subscribers;
    box.appendChild(tile("Via TURN relay", conns ? [fmtNum(j.totals.relay / conns * 100), "%"] : "–", conns ? j.totals.relay + " of " + conns + " connections · " + j.totals.tcp + " TCP" : "no media connections"));
  }
  const fdPct = m.fd_max_pct;
  box.appendChild(tile("File descriptors", isNum(m.fd_hpb_total) ? fmtNum(m.fd_hpb_total) : isNum(m.fd_signaling) ? fmtNum(m.fd_signaling) : "–", isNum(fdPct) ? "max " + fmtNum(fdPct, 1) + " % of a process limit" : "not readable"));
  box.appendChild(tile("CPU (HPB)", isNum(m.cpu_hpb_pct) ? [fmtNum(m.cpu_hpb_pct, 1), "%"] : "–", "host " + fmtNum(s.system.host.cpu_pct, 0) + " % · load " + fmtNum(s.system.host.load[0], 2)));
}

function table(headers, rows, emptyText) {
  const thead = el("thead", null, el("tr", null, headers.map((h) => el("th", { class: h.r ? "r" : null, text: h.t || h, title: h.title }))));
  const tbody = el("tbody");
  if (!rows.length) tbody.appendChild(el("tr", { class: "empty-row" }, el("td", { colspan: headers.length, text: emptyText })));
  for (const r of rows) tbody.appendChild(r);
  return el("table", null, [thead, tbody]);
}

function td(text, cls, title) { return el("td", { class: cls, text: text, title: title }); }

function renderRooms(s) {
  const box = document.getElementById("rooms");
  box.textContent = "";
  const rows = (s.signaling.room_list || []).map((r) => {
    const types = Object.keys(r.by_type || {}).sort().map((k) => k + ": " + r.by_type[k]).join(", ");
    return el("tr", null, [
      el("td", null, el("span", { class: "mono", text: "#" + r.id })),
      td(fmtNum(r.in_call), "r"), td(fmtNum(r.sessions), "r"), td(types, "muted"),
    ]);
  });
  box.appendChild(table(["Room", { t: "In call", r: 1 }, { t: "Sessions", r: 1 }, "Client types"], rows,
    s.signaling.ok ? "No active conversations" : "Signaling server not reachable"));
}

function lossCell(v) {
  if (!isNum(v)) return td("–", "r");
  const cls = v >= 5 ? "crit" : v >= 1 ? "warn" : "good";
  return el("td", { class: "r" }, el("span", { class: "badge " + cls, text: fmtNum(v, v < 10 ? 1 : 0) + " %" }));
}
function qualityCell(q) {
  if (!isNum(q)) return td("–", "r");
  const cls = q < 60 ? "crit" : q < 85 ? "warn" : "good";
  return el("td", { class: "r", title: "Janus link quality (0–100)" }, el("span", { class: "badge " + cls, text: String(q) }));
}
function connCell(c) {
  const parts = [];
  if (c.candidate_type) parts.push(el("span", { class: "pill" + (c.candidate_type === "relay" ? " relay" : ""), text: c.candidate_type === "relay" ? "TURN" : c.candidate_type }));
  if (c.transport) parts.push(el("span", { class: "pill", text: c.transport.toUpperCase() }));
  if (c.ip_version) parts.push(el("span", { class: "pill", text: "IPv" + c.ip_version }));
  if (c.ice_state && !["connected", "ready", "completed"].includes(c.ice_state)) parts.push(el("span", { class: "pill", text: "ICE " + c.ice_state }));
  return el("td", null, parts);
}
function codecs(media) {
  return media.map((m) => (m.codec || m.type) + (m.layers ? " ×" + m.layers : "")).join(" + ");
}

function renderStreams(s) {
  const box = document.getElementById("streams");
  box.textContent = "";
  const j = s.janus;
  if (!j.enabled) { box.appendChild(el("p", { class: "muted", text: "Janus Admin API is disabled (JANUS_ENABLED=false)." })); return; }
  const headers = ["", "Participant", "Stream", "Client address", "Connection", "Codecs",
    { t: "Upload", r: 1 }, { t: "Loss", r: 1 }, { t: "Jitter", r: 1 }, { t: "RTT", r: 1 }, { t: "Quality", r: 1 },
    { t: "Receivers", r: 1 }, { t: "Sent to receivers", r: 1 }, { t: "Connected", r: 1 }];
  const rows = [];
  for (const p of j.publishers || []) {
    const open = state.expanded.has(p.handle_id);
    const jit = Math.max(...p.media.map((m) => (isNum(m.jitter_ms) ? m.jitter_ms : -1)));
    const btn = p.subscribers.length ? el("button", {
      class: "expander", "aria-expanded": open ? "true" : "false", title: "Show receivers", text: open ? "▾" : "▸",
      onclick: () => { open ? state.expanded.delete(p.handle_id) : state.expanded.add(p.handle_id); renderStreams(state.snapshot); },
    }) : null;
    rows.push(el("tr", null, [
      el("td", null, btn),
      el("td", null, el("span", { class: "mono", text: p.participant ? "P-" + p.participant : "handle " + p.handle_id })),
      td(p.stream === "screen" ? "Screen" : "Camera/Mic"),
      el("td", null, el("span", { class: "mono", text: p.conn.client_ip || "–" })),
      connCell(p.conn),
      td(codecs(p.media), "muted"),
      td(joinU(fmtBits(p.in_bps)), "r"),
      lossCell(p.loss_pct),
      td(jit >= 0 ? fmtNum(jit) + " ms" : "–", "r"),
      td(isNum(p.rtt_ms) ? fmtNum(p.rtt_ms) + " ms" : "–", "r"),
      qualityCell(p.quality),
      td(fmtNum(p.subscribers.length), "r"),
      td(joinU(fmtBits(p.subs_out_bps)), "r"),
      td(fmtDuration(p.conn.connected_sec), "r"),
    ]));
    if (open) {
      for (const sub of p.subscribers) {
        rows.push(el("tr", { class: "sub" }, [
          td(""), td("receiver", "muted"), td(sub.paused ? "paused" : ""),
          el("td", null, el("span", { class: "mono", text: sub.conn.client_ip || "–" })),
          connCell(sub.conn), td(codecs(sub.media), "muted"),
          td(joinU(fmtBits(sub.out_bps)), "r"), lossCell(sub.loss_pct),
          td(isNum(sub.jitter_ms) ? fmtNum(sub.jitter_ms) + " ms" : "–", "r"),
          td(isNum(sub.rtt_ms) ? fmtNum(sub.rtt_ms) + " ms" : "–", "r"),
          qualityCell(sub.quality), td(""), td(""), td(fmtDuration(sub.conn.connected_sec), "r"),
        ]));
      }
    }
  }
  box.appendChild(table(headers, rows, j.ok ? "No published streams" : "Janus Admin API not reachable"));
  const cfg = j.config;
  const cfgLine = (badgeCls, badgeText, text) => box.appendChild(el("p", { class: "small" }, [
    el("span", { class: "badge " + badgeCls, text: badgeText }), " ", el("span", { class: "muted", text: text }),
  ]));
  if (cfg && cfg.state !== "active") {
    const label = { restart_pending: ["warn", "Restart pending"], not_patched: ["warn", "Admin API disabled"], error: ["crit", "Config error"], unknown: ["", "Config unknown"] }[cfg.state] || ["", cfg.state];
    cfgLine(label[0], label[1], (cfg.message || "") + (cfg.patched_at ? " (patched " + new Date(cfg.patched_at).toLocaleString() + ")" : ""));
  }
  if (cfg && cfg.turn) {
    const t = cfg.turn;
    const label = { active: ["good", "TURN"], restart_pending: ["warn", "TURN: restart pending"], external: ["", "TURN"], error: ["crit", "TURN error"], unknown: ["", "TURN unknown"] }[t.state] || ["", "TURN"];
    cfgLine(label[0], label[1], (t.message || "") + (t.expires ? " · credentials valid until " + new Date(t.expires).toLocaleDateString() : ""));
  }
  if (cfg && cfg.restarted_at) {
    cfgLine("", "Janus restarted", "by hpb-live at " + new Date(cfg.restarted_at).toLocaleString() + " to apply the configuration");
  }
  if (j.ok) {
    box.appendChild(el("p", { class: "muted small", text:
      "Janus " + (j.version || "") + " · " + j.sessions + " session(s), " + j.handles + " handle(s), " + j.video_rooms + " video room(s)" +
      (j.orphan_subscribers ? " · " + j.orphan_subscribers + " subscription(s) without publisher" : "") +
      " · polled in " + j.poll_ms + " ms" }));
  }
}

function fmtMs(v) { return v < 1 ? "<1 ms" : v < 1000 ? fmtNum(v) + " ms" : fmtNum(v / 1000) + " s"; }

function fmtInterval(sec) { return sec % 60 === 0 ? sec / 60 + " min" : fmtDuration(sec); }

function stepCell(step, emptyText) {
  if (!step) return td(emptyText || "–", "muted");
  if (!step.ok && !step.error) return el("td", { class: "cell-msg muted small", text: step.note || "–" });
  const parts = [];
  if (step.ok) {
    parts.push(el("span", { class: "badge good", text: fmtMs(step.ms) }));
    if (step.addr) parts.push(el("div", { class: "mono small", text: step.addr, title: step.note || "" }));
    if (step.hint) parts.push(el("div", { class: "muted small", text: step.hint, title: step.note || "" }));
  } else {
    parts.push(el("span", { class: "badge crit", text: "failed" }));
    parts.push(el("div", { class: "small", text: step.error }));
    if (step.note) parts.push(el("div", { class: "muted small", text: step.note }));
  }
  return el("td", { class: "cell-msg" }, parts);
}

function tlsCell(t) {
  if (!t) return td("–", "muted");
  const until = t.not_after && !t.not_after.startsWith("0001") ? "valid until " + new Date(t.not_after).toLocaleDateString() : "";
  const parts = [el("span", { class: "badge " + (t.verify_error ? "warn" : "good"), text: t.verify_error ? "not trusted" : "valid" })];
  parts.push(el("div", { class: "small", text: [t.version, t.subject, until].filter(Boolean).join(" · ") }));
  if (t.verify_error) parts.push(el("div", { class: "muted small", text: t.verify_error + " (browsers using turns: reject it; Janus does not check)" }));
  return el("td", { class: "cell-msg" }, parts);
}

function renderTURN(s) {
  const box = document.getElementById("turn"), note = document.getElementById("turn-note"), btn = document.getElementById("turn-run");
  const t = s.turn_test;
  box.textContent = "";
  btn.disabled = state.turnRunning || (t && t.running);
  btn.textContent = btn.disabled ? "Testing…" : "Test now";
  const every = t && t.interval ? "every " + fmtInterval(t.interval) : "on demand only (TURN_TEST_INTERVAL=0)";
  if (!t || (!t.result && !t.error)) {
    note.textContent = "Tests " + every;
    box.appendChild(el("p", { class: "muted pad", text: "No test yet. The first test runs 20 s after start." }));
    return;
  }
  if (t.error) {
    note.textContent = "Tests " + every;
    box.appendChild(el("p", { class: "pad" }, [el("span", { class: "badge crit", text: "Not configured" }), " ", el("span", { class: "muted", text: t.error })]));
    return;
  }
  const r = t.result;
  const addrs = (r.addresses || []).filter((a) => a !== r.server);
  note.textContent = r.server + (addrs.length ? " (" + addrs.join(", ") + ")" : "") +
    " · tested " + new Date(r.time).toLocaleTimeString() + " in " + fmtMs(r.duration_ms) + " · " + every;
  if (r.error) {
    box.appendChild(el("p", { class: "pad" }, [el("span", { class: "badge crit", text: "Failed" }), " ", el("span", { text: r.error })]));
    return;
  }
  const headers = ["Transport", "Connect", { t: "STUN binding", title: "Mapped address: this host's public address as seen by the server" },
    { t: "TURN allocation", title: "Allocation with credentials derived from the secret; shows the relay address" },
    { t: "Relay round trip", title: "A packet from a second socket to the relay address and back" }, "TLS certificate"];
  const rows = r.checks.map((c) => el("tr", null, [
    el("td", null, [el("span", { class: "badge " + (c.ok ? "good" : "crit"), text: c.transport.toUpperCase() + " " + c.port }),
      t.janus_target === c.transport + ":" + c.port ? el("div", { class: "muted small", text: "used by Janus" }) : null]),
    stepCell(c.connect, c.transport === "udp" ? "n/a" : "–"),
    stepCell(c.stun), stepCell(c.allocate), stepCell(c.relay), tlsCell(c.tls),
  ]));
  box.appendChild(table(headers, rows, "No targets"));
}

async function runTURNTest() {
  state.turnRunning = true;
  if (state.snapshot) renderTURN(state.snapshot);
  try {
    const res = await fetch("api/turntest", { method: "POST", headers: { "X-Requested-With": "hpb-live" }, credentials: "same-origin" });
    const data = await res.json();
    if (state.snapshot) state.snapshot.turn_test = data;
  } catch (e) {
    console.warn("turn test failed", e);
  } finally {
    state.turnRunning = false;
    if (state.snapshot) renderTURN(state.snapshot);
  }
}

function renderClients(s) {
  const box = document.getElementById("clients");
  box.textContent = "";
  const j = s.janus;
  if (!j.enabled) return;
  const rows = (j.clients || []).map((c) => el("tr", null, [
    el("td", null, el("span", { class: "mono", text: c.ip })),
    td(c.participants.length ? c.participants.map((p) => "P-" + p).join(", ") : "–", "mono"),
    td(fmtNum(c.publishing), "r"), td(fmtNum(c.receiving), "r"),
    td(joinU(fmtBits(c.up_bps)), "r"), td(joinU(fmtBits(c.down_bps)), "r"),
    lossCell(c.worst_loss_pct),
    td(isNum(c.avg_rtt_ms) ? fmtNum(c.avg_rtt_ms) + " ms" : "–", "r"),
    el("td", null, c.candidate_types.map((t) => el("span", { class: "pill" + (t === "relay" ? " relay" : ""), text: t === "relay" ? "TURN" : t }))
      .concat(c.transports.map((t) => el("span", { class: "pill", text: t.toUpperCase() })))),
  ]));
  box.appendChild(table(["Client address", "Participants", { t: "Publishing", r: 1 }, { t: "Receiving", r: 1 },
    { t: "Upload", r: 1 }, { t: "Download", r: 1 }, { t: "Worst loss", r: 1 }, { t: "Avg RTT", r: 1 }, "Connection"], rows,
    j.ok ? "No media connections" : "Janus Admin API not reachable"));
  box.appendChild(el("p", { class: "muted small", text: "Client addresses are shown live only and are never stored. Connections relayed through a TURN server (eturnal in the container or an external one such as coturn) are attributed to the client address from its ICE candidates." }));
}

function meter(pct) {
  const cls = pct >= 95 ? "crit" : pct >= 80 ? "warn" : "";
  return el("span", { class: "meter " + cls, title: fmtNum(pct, 1) + " %" }, el("span", { style: "width:" + Math.min(100, Math.max(0, pct)).toFixed(1) + "%" }));
}

function renderProcesses(s) {
  const box = document.getElementById("processes");
  box.textContent = "";
  const rows = (s.system.processes || []).map((g) => {
    let fd;
    if (g.fds < 0) fd = el("td", { class: "muted", text: g.fd_error || "not readable" });
    else fd = el("td", null, [g.fd_limit ? meter(g.fd_pct) : null, el("span", { class: "num", text: fmtNum(g.fds) + (g.fd_limit ? " / " + fmtNum(g.fd_limit) + " (" + fmtNum(g.fd_pct, 1) + " %)" : "") })]);
    return el("tr", null, [
      td(g.role), td(g.pids.length > 6 ? g.pids.slice(0, 6).join(", ") + " … (+" + (g.pids.length - 6) + ")" : g.pids.join(", "), "mono muted", g.pids.length > 6 ? g.count + " processes" : null), td(fmtNum(g.cpu_pct, 1) + " %", "r"),
      td(joinU(fmtBytes(g.rss)), "r"), td(fmtNum(g.threads), "r"), fd, td(fmtDuration(g.uptime_s), "r"),
    ]);
  });
  box.appendChild(table(["Process", "PIDs", { t: "CPU", r: 1, title: "100 % = one core" }, { t: "Memory", r: 1 }, { t: "Threads", r: 1 }, "File descriptors (open / limit)", { t: "Uptime", r: 1 }], rows, "No processes visible"));
  if (!s.system.pid_namespace_shared) {
    box.appendChild(el("p", { class: "muted small", text: "Only hpb-live itself is visible. Add pid: \"service:<hpb>\" to the compose service to see the HPB processes." }));
  }
}

function kv(pairs) {
  const dl = el("dl", { class: "kv" });
  for (const [k, v] of pairs) {
    dl.appendChild(el("dt", { text: k }));
    dl.appendChild(el("dd", null, v instanceof Node ? v : document.createTextNode(v === undefined || v === null || v === "" ? "–" : String(v))));
  }
  return dl;
}

function card(title, body) {
  return el("div", { class: "card" }, [el("div", { class: "card-head" }, el("h3", { text: title })), body]);
}

function byType(obj) {
  const keys = Object.keys(obj || {}).sort();
  return keys.length ? keys.map((k) => k + ": " + fmtNum(obj[k])).join(", ") : "–";
}

function renderDetails(s) {
  const box = document.getElementById("details");
  box.textContent = "";
  const sig = s.signaling, n = s.system.net, h = s.system.host;
  const mcu = sig.mcu;
  box.appendChild(card("Signaling server", kv([
    ["Status", el("span", { class: "badge " + (sig.ok ? "good" : "crit"), text: sig.ok ? "reachable" : (sig.error || "not reachable") })],
    ["Version", sig.version],
    ["Janus connection", mcu ? el("span", { class: "badge " + (mcu.connected ? "good" : "crit"), text: mcu.connected ? "connected" + (mcu.connected_since ? " for " + fmtDuration((Date.now() - Date.parse(mcu.connected_since)) / 1000) : "") : "disconnected" }) : "–"],
    ["Publishers (by type)", byType(sig.publishers)],
    ["Subscribers (by type)", byType(sig.subscribers)],
    ["Client WebSocket RTT", isNum(sig.client_rtt_p50_ms) ? "p50 " + fmtNum(sig.client_rtt_p50_ms) + " ms · p95 " + fmtNum(sig.client_rtt_p95_ms) + " ms" : "–"],
    ["Requests to Nextcloud", isNum(sig.backend_request_rate) ? fmtNum(sig.backend_request_rate, 2) + "/s" + (isNum(sig.backend_avg_ms) ? " · avg " + fmtNum(sig.backend_avg_ms) + " ms" : "") + (sig.backend_error_rate ? " · errors " + fmtNum(sig.backend_error_rate, 2) + "/s" : "") : "–"],
    ["Signaling messages", FORMATS.rate.fmt(sig.message_rate)],
    ["Client WebSocket traffic", isNum(sig.client_rx_bps) ? "in " + joinU(fmtBits(sig.client_rx_bps)) + " · out " + joinU(fmtBits(sig.client_tx_bps)) : "–"],
    ["Sessions since start", fmtNum(sig.sessions_total)],
    ["Goroutines", fmtNum(sig.goroutines)],
  ])));
  const ifaces = (n.interfaces || []).map((i) => i.name + ": ↓ " + joinU(fmtBits(i.rx_bps)) + " ↑ " + joinU(fmtBits(i.tx_bps)) + (i.errors || i.drops ? " (errors " + i.errors + ", drops " + i.drops + ")" : "")).join("\n");
  box.appendChild(card("Network (HPB container)", kv([
    ["Interfaces", ifaces || "–"],
    ["TCP sockets", fmtNum(n.tcp_inuse) + " in use · " + fmtNum(n.tcp_timewait) + " time-wait"],
    ["UDP sockets", fmtNum(n.udp_inuse) + " in use"],
    ["UDP datagrams", "in " + fmtNum(n.udp_in_ps) + "/s · out " + fmtNum(n.udp_out_ps) + "/s"],
    ["UDP errors", "input " + FORMATS.rate.fmt(n.udp_in_err_ps) + " · rcvbuf " + FORMATS.rate.fmt(n.udp_rcvbuf_err_ps) + " · sndbuf " + FORMATS.rate.fmt(n.udp_sndbuf_err_ps)],
  ])));
  box.appendChild(card("Host", kv([
    ["CPU", fmtNum(h.cpu_pct, 1) + " % of " + h.cpus + " cores"],
    ["Load average", h.load.map((v) => fmtNum(v, 2)).join(" / ")],
    ["Memory", joinU(fmtBytes(h.mem_total - h.mem_available)) + " of " + joinU(fmtBytes(h.mem_total)) + " (" + fmtNum(h.mem_pct, 0) + " %)"],
    ["Kernel file handles", fmtNum(h.file_alloc) + " of " + fmtNum(h.file_max)],
    ["Uptime", fmtDuration(h.uptime_s)],
  ])));
}

function renderLive(s, source) {
  state.snapshot = s;
  state.lastUpdate = Date.now();
  state.lastSource = source || "stream";
  document.getElementById("hpb-version").textContent = s.version;
  document.getElementById("footer").textContent = "hpb-live " + s.version + " · updated every " + s.interval + " s";
  renderAlerts(s.alerts);
  renderTiles(s);
  renderRooms(s);
  renderStreams(s);
  renderClients(s);
  renderTURN(s);
  renderProcesses(s);
  renderDetails(s);
  for (const c of state.charts) c.setCurrent(s.metrics);
  updateLiveIndicator();
}

function updateLiveIndicator() {
  const dot = document.getElementById("live-dot"), text = document.getElementById("live-text");
  if (!state.lastUpdate) { dot.className = "dot"; text.textContent = "connecting…"; return; }
  const age = (Date.now() - state.lastUpdate) / 1000;
  const interval = state.snapshot ? state.snapshot.interval : 5;
  const s = state.snapshot;
  if (age > interval * 4) {
    dot.className = "dot down";
    text.textContent = "no updates for " + fmtDuration(age);
    text.title = "Neither the live stream nor polling got data; is hpb-live running?";
    return;
  }
  const problem = s && (!s.signaling.ok || (s.janus.enabled && !s.janus.ok));
  const polled = state.lastSource === "poll";
  dot.className = "dot " + (problem || polled ? "stale" : "ok");
  const parts = [];
  if (problem) parts.push("degraded");
  if (polled) parts.push("polling");
  if (!parts.length) parts.push("live");
  text.textContent = parts.join(" · ") + " · " + new Date(state.lastUpdate).toLocaleTimeString();
  text.title = polled ? "The live stream (api/live) delivers nothing, so the dashboard polls every " + interval + " s. A proxy may be buffering the stream; see README, troubleshooting." : "";
}

// ---------- history ----------

function allKeys() {
  const k = new Set();
  for (const c of CHARTS) for (const s of c.series) k.add(s.key);
  return [...k];
}

async function loadHistory() {
  const range = state.range;
  const secs = RANGES.find((r) => r[0] === range)[1];
  state.charts.forEach((c) => c.setLoading(true));
  try {
    const width = Math.min(1000, Math.max(200, Math.floor((document.getElementById("charts").clientWidth || 900) / 2)));
    const res = await fetch("api/history?range=" + range + "&points=" + width + "&keys=" + allKeys().join(","), { credentials: "same-origin" });
    if (res.status === 401) { location.href = "login"; return; }
    if (!res.ok) throw new Error("HTTP " + res.status);
    const d = await res.json();
    const now = Date.now() / 1000;
    const data = { ts: d.ts, step: d.step, from: now - secs, to: now, values: d.values, max: d.max };
    for (const c of state.charts) c.setData(data, range);
    document.getElementById("history-note").textContent = d.step > 5 ? "resolution " + fmtDuration(d.step) + ", averaged" : "";
  } catch (e) {
    document.getElementById("history-note").textContent = "history unavailable: " + e.message;
  } finally {
    state.charts.forEach((c) => c.setLoading(false));
  }
  scheduleHistory();
}

function scheduleHistory() {
  clearTimeout(state.historyTimer);
  const secs = RANGES.find((r) => r[0] === state.range)[1];
  const every = secs <= 3600 ? 10000 : secs <= 86400 ? 60000 : 300000;
  state.historyTimer = setTimeout(loadHistory, every);
}

function setupHistory() {
  const filters = document.getElementById("range-filters");
  for (const [r] of RANGES) {
    filters.appendChild(el("button", {
      type: "button", text: r, "aria-pressed": r === state.range ? "true" : "false",
      onclick: (e) => {
        state.range = r;
        try { localStorage.setItem("hpb-live-range", r); } catch (_) { /* ignore */ }
        filters.querySelectorAll("button").forEach((b) => b.setAttribute("aria-pressed", b === e.currentTarget ? "true" : "false"));
        loadHistory();
        loadDaily();
      },
    }));
  }
  const grid = document.getElementById("charts");
  state.charts = CHARTS.map((c) => new LineChart(grid, c));
  loadHistory();
}

// ---------- daily peaks ----------

const DAILY = [
  ["call_sessions", "In call", "count"], ["sessions", "Sessions", "count"], ["janus_publishers", "Streams", "count"],
  ["janus_subscribers", "Subscriptions", "count"], ["net_rx_bps", "Net ↓", "bits"], ["net_tx_bps", "Net ↑", "bits"],
  ["janus_loss_pct", "Loss", "pct"], ["cpu_hpb_pct", "CPU (HPB)", "pct"], ["fd_hpb_total", "FDs", "count"], ["fd_max_pct", "FD % of limit", "pct"],
];

// dailyCell shows a daily peak; the time of the peak is in the tooltip, and
// visible for metrics whose peak is a 1-minute average (packet loss).
function dailyCell(r, key, fmt, isAvg) {
  const v = r.values[key];
  const at = (r.at || {})[key];
  if (!isNum(v) || v <= 0 || !at) return td(fmt(v), "r");
  const title = (isAvg ? "highest 1-minute average, " : "peak ") + "at " + at;
  return el("td", { class: "r", title: title }, [fmt(v), isAvg ? el("span", { class: "muted small", text: " " + at }) : null]);
}

async function loadDaily() {
  const box = document.getElementById("daily");
  try {
    const res = await fetch("api/daily?days=31&keys=" + DAILY.map((d) => d[0]).join(","), { credentials: "same-origin" });
    if (!res.ok) throw new Error("HTTP " + res.status);
    const rows = await res.json();
    const avg = new Set(rows.length ? rows[0].avg || [] : []);
    const headers = DAILY.map((d) => ({
      t: d[1], r: 1,
      title: avg.has(d[0])
        ? "Highest 1-minute average of the day and the minute it happened (a few seconds of loss, e.g. while a client reconnects, do not count as the whole minute)"
        : "Highest 5-second value of the day; hover a value for the time",
    }));
    box.textContent = "";
    box.appendChild(table([{ t: "Day" }].concat(headers), rows.map((r) => el("tr", null,
      [td(r.day, "num")].concat(DAILY.map((d) => dailyCell(r, d[0], FORMATS[d[2]].fmt, avg.has(d[0])))))), "No data yet"));
  } catch (e) {
    box.textContent = "Daily peaks unavailable: " + e.message;
  }
}

// ---------- live stream ----------

// The live stream can stall without an error event: a proxy that buffers it,
// or a connection that died silently (e.g. hpb-live was restarted behind a
// proxy). A watchdog then reconnects with backoff and polls api/snapshot in
// the meantime, so the dashboard stays current either way.
function connectLive() {
  const L = state.live;
  if (L.es) L.es.close();
  const es = new EventSource("api/live");
  L.es = es;
  L.started = Date.now();
  es.addEventListener("snapshot", (e) => {
    if (L.es !== es) return;
    L.lastEvent = Date.now();
    L.retryMs = 20000;
    L.polling = false;
    try { renderLive(JSON.parse(e.data), "stream"); } catch (err) { console.error(err); }
  });
  es.onerror = () => {
    if (L.es !== es) return;
    updateLiveIndicator();
    // A 401 closes the stream permanently; check whether we are still logged in.
    if (es.readyState === EventSource.CLOSED) {
      L.es = null;
      fetch("api/snapshot", { credentials: "same-origin" }).then((r) => {
        if (r.status === 401) location.href = "login";
        else setTimeout(connectLive, 3000);
      }).catch(() => setTimeout(connectLive, 5000));
    }
  };
}

async function pollSnapshot() {
  try {
    const res = await fetch("api/snapshot", { credentials: "same-origin", cache: "no-store" });
    if (res.status === 401) { location.href = "login"; return; }
    if (res.ok) renderLive(await res.json(), "poll");
  } catch (_) { /* indicator shows the age */ }
}

function liveWatchdog() {
  const L = state.live, now = Date.now();
  const interval = (state.snapshot ? state.snapshot.interval : 5) * 1000;
  // The server sends the latest snapshot right after connecting, so a stream
  // that never delivered anything is stuck after a few seconds already.
  const limit = L.lastEvent ? Math.max(20000, interval * 4) : 6000;
  const quiet = now - Math.max(L.lastEvent, L.started);
  if (L.es && quiet > limit) {
    L.polling = true;
    if (now - L.started > L.retryMs) {
      L.retryMs = Math.min(L.retryMs * 2, 300000);
      connectLive();
    }
  }
  if (L.polling && now - L.pollAt >= interval) {
    L.pollAt = now;
    pollSnapshot();
  }
  updateLiveIndicator();
}

function setupTheme() {
  document.getElementById("theme-toggle").addEventListener("click", () => {
    const root = document.documentElement;
    const cur = root.getAttribute("data-theme") || (matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
    const next = cur === "dark" ? "light" : "dark";
    root.setAttribute("data-theme", next);
    try { localStorage.setItem("hpb-live-theme", next); } catch (_) { /* ignore */ }
    state.charts.forEach((c) => c.render());
  });
}

document.addEventListener("DOMContentLoaded", () => {
  if (!RANGES.some((r) => r[0] === state.range)) state.range = "1h";
  setupTheme();
  document.getElementById("turn-run").addEventListener("click", runTURNTest);
  setupHistory();
  loadDaily();
  connectLive();
  setInterval(liveWatchdog, 2000);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "visible" && Date.now() - state.live.lastEvent > 20000) connectLive();
  });
  setInterval(loadDaily, 600000);
});
