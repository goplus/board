// Board's standalone line chart. No dependencies or page-wide styles.
(() => {
  "use strict";
  const origin = new URL(document.currentScript.src || location.href).origin;
  const observers = new WeakMap();
  const palette = ["#1764ce", "#018372", "#bd5612", "#8644c8", "#c82e63", "#537719", "#147993", "#5a6380"];
  const css = `
    :host { all: initial; display: block; font: 13px/1.5 system-ui, sans-serif; color: #23374f; background: white; overflow-wrap: anywhere }
    header, .values, .details, .values span { display: flex; align-items: baseline; flex-wrap: wrap; gap: 5px 18px }
    header { justify-content: space-between; font-weight: 650; font-size: 15px }
    header span { font-size: 12px; color: #63758a }
    svg { display: block; width: 100%; height: 230px; cursor: crosshair; touch-action: pan-y }
    svg:focus-visible { outline: 2px solid #1764ce; outline-offset: 2px }
    text { font-size: 11px; fill: #546882; font-variant-numeric: tabular-nums }
    .values { padding: 9px 0; font-size: 12px; font-variant-numeric: tabular-nums }
    .values span { gap: 6px; align-items: center }
    .values i { flex: none; width: 9px; height: 9px; border-radius: 50% }
    .details { border-top: 1px solid #e2e9f1; padding-top: 9px; color: #53677d; font-size: 12px }
    .details b { color: #23374f; font-family: ui-monospace, monospace }
    a { color: #175bac; text-underline-offset: 2px }
  `;

  function add(parent, name, text, className) {
    const node = document.createElement(name);
    if (text != null) node.textContent = text;
    if (className) node.className = className;
    parent.append(node);
    return node;
  }

  function svg(parent, name, attrs, text) {
    const node = document.createElementNS("http://www.w3.org/2000/svg", name);
    for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, v);
    if (text != null) node.textContent = text;
    parent.append(node);
    return node;
  }

  function details(row, point) {
    row.replaceChildren();
    add(row, "b", point.x);
    for (const [key, value] of Object.entries(point.meta || {})) {
      const field = add(row, "span", key + ": ");
      if (typeof value === "string" && /^https?:\/\//i.test(value) && URL.canParse(value)) {
        const link = add(field, "a", value);
        link.href = value;
        link.target = "_blank";
        link.rel = "noopener noreferrer";
      } else {
        field.append(typeof value === "string" ? value : JSON.stringify(value));
      }
    }
  }

  function render(element, data, options = {}) {
    if (options.type && options.type !== "line") throw new Error("Unsupported Board chart type");
    const markerKeys = options.markers || [];
    if (markerKeys.length > 2) throw new RangeError("Board supports at most two markers");
    const {points, series} = data;
    const visible = options.visible || series.map((_, i) => i);
    const color = i => options.colors?.[i] || palette[i % palette.length];
    const format = options.formatValue || String;
    const formatX = options.formatX || (x => x.length > 12 ? x.slice(0, 10) + "…" : x);
    const title = data.title || data.id;
    const host = document.createElement("div");
    host.className = "board-chart";
    observers.get(element)?.disconnect();
    observers.delete(element);
    element.replaceChildren(host);
    const root = host.attachShadow({mode: "open"});
    add(root, "style", css);
    const header = add(root, "header", title);
    if (data.unit) add(header, "span", data.unit);

    let low = Infinity, high = -Infinity;
    for (const point of points) {
      for (const i of visible) {
        const v = point.y[i];
        if (!Number.isFinite(v)) continue;
        low = Math.min(low, v);
        high = Math.max(high, v);
      }
    }
    if (!points.length || !visible.length) {
      add(root, "p", "No measurements for this selection.");
      return;
    }
    // Keep ticks and metadata inspectable even when every observation is missing.
    const empty = low === Infinity;
    if (empty) low = high = 0;
    const plot = svg(root, "svg", {
      role: "slider", tabindex: 0, "aria-label": title + " · Use arrow keys to inspect points",
      "aria-valuemin": 1, "aria-valuemax": points.length,
    });
    // Keep the shared tooltip below the plot so it never covers the data,
    // remains readable on touchscreens and its links are keyboard reachable.
    const tip = add(root, "div");
    tip.setAttribute("role", "tooltip");
    const legend = add(tip, "div", null, "values");
    const values = visible.map(i => {
      const item = add(legend, "span");
      add(item, "i").style.backgroundColor = color(i);
      item.append(series[i]);
      return add(item, "b");
    });
    const row = add(tip, "div", null, "details");
    const last = points.length - 1;
    let selected = last;
    let width, left, step, cursor;
    const x = i => last ? left + i * step : (left + width - 12) / 2;
    const top = 18, bottom = 194;
    // Scale first so the range of two finite values cannot overflow.
    const scale = Math.max(Math.abs(high), Math.abs(low)) || 1;
    const pad = (high / scale - low / scale || 1) * 0.08;
    const min = low >= 0 && high > 0 ? Math.max(0, low / scale - pad) : low / scale - pad;
    const max = high / scale + pad;
    const y = v => top + (bottom - top) * ((max - v / scale) / (max - min));

    function inspect(index) {
      selected = Math.max(0, Math.min(last, index));
      const p = points[selected];
      cursor.replaceChildren();
      svg(cursor, "line", {y1: top, y2: bottom, stroke: "#73849b", "stroke-dasharray": "3 3"});
      cursor.setAttribute("transform", "translate(" + x(selected) + ",0)");
      visible.forEach((i, j) => {
        const v = p.y[i];
        values[j].textContent = Number.isFinite(v) ? format(v) : "—";
        if (Number.isFinite(v)) svg(cursor, "circle", {cy: y(v), r: 4, fill: color(i), stroke: "white", "stroke-width": 1.5});
      });
      details(row, p);
      plot.setAttribute("aria-valuenow", selected + 1);
      plot.setAttribute("aria-valuetext", [p.x, ...visible.map((i, j) => series[i] + " " + values[j].textContent)].join(", "));
    }

    function draw() {
      if (width === plot.clientWidth) return;
      width = plot.clientWidth;
      plot.replaceChildren();
      const ticksY = empty ? [] : Array.from({length: 5}, (_, i) => (max - (max - min) * i / 4) * scale);
      // Only the default formatter can increase precision. A custom formatter
      // may convert units, so it must see the same raw values as the readout.
      let labels;
      for (let digits = 6; digits <= 17; digits++) {
        labels = ticksY.map(v => {
          if (!Number.isFinite(v)) return "";
          return options.formatValue ? String(format(v)) : String(+v.toPrecision(digits));
        });
        if (options.formatValue || new Set(labels).size === labels.length) break;
      }
      left = Math.min(width * 0.32, 13 + 7 * Math.max(0, ...labels.map(t => t.length)));
      if (empty) svg(plot, "text", {x: width / 2, y: 108, "text-anchor": "middle"}, "No measurements for this selection.");
      step = (width - left - 12) / Math.max(1, last);
      const singleLabel = new Set(labels).size === 1;
      labels.forEach((label, i) => {
        const py = top + (bottom - top) * i / 4;
        svg(plot, "line", {x1: left, x2: width - 12, y1: py, y2: py, stroke: "#e1e9f2"});
        if (!label || i !== (singleLabel ? 2 : labels.indexOf(label))) return;
        svg(plot, "text", {x: left - 9, y: py + 4, "text-anchor": "end"}, label);
      });
      const spacing = Math.max(64, 12 + 11 * Math.max(formatX(points[0].x).length, formatX(points[last].x).length));
      const ticks = Math.min(last, Math.max(1, Math.floor((width - left) / spacing)));
      for (let t = 0; t <= ticks; t++) {
        const i = ticks ? Math.round(last * t / ticks) : 0;
        const anchor = ticks && !t ? "start" : ticks && t === ticks ? "end" : "middle";
        svg(plot, "text", {x: x(i), y: bottom + 22, "text-anchor": anchor}, formatX(points[i].x));
      }
      const markers = markerKeys.map(key => points.findIndex(p => p.x === key));
      for (const [n, i] of markers.entries()) {
        if (i < 0) continue;
        svg(plot, "line", {x1: x(i), x2: x(i), y1: top, y2: bottom, stroke: "#334e73", "stroke-dasharray": "5 3"});
        const other = markers[1 - n];
        const offset = other >= 0 && Math.abs(x(i) - x(other)) < 12 ? Math.sign(i - other) * 5 : 0;
        svg(plot, "text", {x: x(i) + offset, y: top - 5, "text-anchor": "middle", "font-weight": 700}, n ? "B" : "A");
      }
      for (const i of visible) {
        let path = "", move = true;
        points.forEach((p, index) => {
          if (!Number.isFinite(p.y[i])) { move = true; return; }
          const px = x(index), py = y(p.y[i]);
          path += (move ? "M" : "L") + px.toFixed(2) + " " + py.toFixed(2);
          // Draw isolated observations even when a dense history hides normal dots.
          if (step > 14 || (move && !Number.isFinite(points[index + 1]?.y[i]))) {
            svg(plot, "circle", {cx: px, cy: py, r: 2.8, fill: color(i)});
          }
          move = false;
        });
        if (path) svg(plot, "path", {d: path, fill: "none", stroke: color(i), "stroke-width": 2, "stroke-linejoin": "round"});
      }
      cursor = svg(plot, "g", {});
      inspect(selected);
    }

    function probe(event) {
      const rect = plot.getBoundingClientRect();
      const i = last ? Math.round(((event.clientX - rect.left) * width / rect.width - left) / step) : 0;
      if (i !== selected) inspect(i);
    }
    // After a click the pointer can travel diagonally to a metadata link.
    let pinned = false;
    plot.addEventListener("pointermove", event => { if (!pinned) probe(event); });
    plot.addEventListener("pointerdown", probe);
    plot.addEventListener("pointerup", () => { pinned = true; });
    plot.addEventListener("pointerleave", () => { pinned = false; });
    plot.addEventListener("keydown", event => {
      const keys = {ArrowLeft: selected - 1, ArrowDown: selected - 1, ArrowRight: selected + 1, ArrowUp: selected + 1, Home: 0, End: last};
      if (!Object.hasOwn(keys, event.key)) return;
      event.preventDefault();
      inspect(keys[event.key]);
    });
    draw();
    const observer = new ResizeObserver(() => {
      // Ignore notifications queued before the chart was replaced.
      if (observers.get(element) === observer) draw();
    });
    observers.set(element, observer);
    observer.observe(plot);
  }

  async function embed(element) {
    const {board, base = origin, limit = "200", type} = element.dataset;
    element.textContent = "Loading chart…";
    try {
      const url = base.replace(/\/$/, "") + "/v1/datasets/" + encodeURIComponent(board);
      const response = await fetch(url + "?limit=" + encodeURIComponent(limit), {credentials: "omit"});
      if (!response.ok) throw new Error("Cannot load Board dataset (HTTP " + response.status + ")");
      render(element, await response.json(), {type});
    } catch (error) {
      element.textContent = error.message;
    }
  }

  window.Board = {render};
  const init = () => document.querySelectorAll("[data-board]").forEach(embed);
  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", init, {once: true});
  else init();
})();
