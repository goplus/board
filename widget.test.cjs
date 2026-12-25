const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {test} = require("node:test");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "widget.js"), "utf8");

// Model only the DOM operations used by the single-file widget.
class Element {
  constructor(name = "div") {
    this.name = name;
    this.children = [];
    this.style = {};
    this.attrs = {};
    this.events = {};
    this.clientWidth = 720;
  }
  append(child) { this.children.push(child); }
  replaceChildren(...children) { this.children = children; }
  attachShadow() { return this.shadowRoot = new Element("shadow"); }
  setAttribute(name, value) { this.attrs[name] = String(value); }
  addEventListener(name, fn) { this.events[name] = fn; }
  getBoundingClientRect() { return {left: 0, width: this.clientWidth}; }
  find(name) {
    return [this, ...this.children, this.shadowRoot].flatMap(child =>
      child === this ? (this.name === name ? [this] : []) : child instanceof Element ? child.find(name) : []);
  }
}

function page(containers = [], fetch, observed = new Map()) {
  const window = {};
  vm.runInNewContext(source, {
    window, URL, fetch,
    document: {
      currentScript: {src: "https://service.test/widget.js"},
      createElement: name => new Element(name),
      createElementNS: (_, name) => new Element(name),
      querySelectorAll: selector => { assert.equal(selector, "[data-board]"); return containers; },
    },
    ResizeObserver: class {
      constructor(callback) { this.callback = callback; }
      observe(plot) { this.plot = plot; observed.set(plot, this.callback); }
      disconnect() { observed.delete(this.plot); }
    },
  });
  return window.Board;
}

const data = {
  title: "Latency", series: ["East", "West"], unit: "ms",
  points: [
    {x: "a", y: [0, -4], meta: {link: "https://example.test/a", nested: {foo: true}}},
    {x: "b", y: [null, 8], meta: {link: "javascript:alert(1)", note: "<img onerror=alert(2)>"}},
    {x: "c", y: [1, 3]},
  ],
};

test("gaps split paths, colors retain series positions and markers follow X", () => {
  const root = new Element();
  page().render(root, data, {visible: [0], colors: ["blue", "green"], markers: ["c", "a"]});
  const paths = root.find("path");
  assert.equal(paths.length, 1);
  assert.equal(paths[0].attrs.stroke, "blue");
  assert.match(paths[0].attrs.d, /^M[\d. ]+M[\d. ]+$/);
  const [a, b] = root.find("text").filter(n => n.textContent === "A" || n.textContent === "B");
  assert.ok(+a.attrs.x > +b.attrs.x);
  page().render(root, data, {visible: [1], colors: ["blue", "green"]});
  assert.equal(root.find("path")[0].attrs.stroke, "green");
  assert.throws(() => page().render(root, data, {type: "pie"}), /Unsupported/);
  assert.throws(() => page().render(root, data, {markers: ["a", "b", "c"]}), /at most two/);
});

test("render keeps input order, formats only X labels and replaces stale content", () => {
  const root = new Element();
  const board = page();
  board.render(root, {...data, points: [...data.points].reverse()}, {formatX: x => "build-" + x});
  const plot = root.find("svg")[0];
  assert.equal(plot.attrs["aria-valuetext"], "a, East 0, West -4");
  assert.deepEqual(root.find("text").slice(-3).map(n => n.textContent), ["build-c", "build-b", "build-a"]);
  plot.events.keydown({key: "Home", preventDefault() {}});
  assert.equal(plot.attrs["aria-valuetext"], "c, East 1, West 3");
  board.render(root, {...data, points: []});
  assert.equal(root.find("svg").length, 0);
  assert.match(root.find("p")[0].textContent, /No measurements/);
});

test("replacing or clearing a chart disconnects only its own resize observer", () => {
  const observed = new Map();
  const board = page([], undefined, observed);
  const a = new Element(), b = new Element();
  board.render(a, data);
  board.render(b, data);
  const [old] = a.find("svg");
  const [other] = b.find("svg");
  const queued = observed.get(old);
  const [path] = old.find("path");

  board.render(a, data);
  assert.equal(observed.has(old), false);
  assert.ok(observed.has(a.find("svg")[0]));
  old.clientWidth = 0;
  queued();
  assert.equal(old.find("path")[0], path);

  board.render(a, {...data, points: []});
  assert.equal(observed.size, 1);
  assert.ok(observed.has(other));
});

test("shared pointer and keyboard cursor exposes text and only safe links", () => {
  const root = new Element();
  page().render(root, data, {formatValue: n => n + "ms"});
  const plot = root.find("svg")[0];
  plot.events.pointermove({clientX: 0});
  assert.equal(plot.attrs["aria-valuetext"], "a, East 0ms, West -4ms");
  const [link] = root.find("a");
  assert.equal(link.href, "https://example.test/a");
  assert.equal(link.target, "_blank");
  assert.match(link.rel, /noopener/);
  assert.ok(root.find("span").some(s => s.children.includes('{"foo":true}')));
  plot.events.keydown({key: "ArrowRight", preventDefault() {}});
  assert.equal(plot.attrs["aria-valuetext"], "b, East —, West 8ms");
  assert.equal(root.find("a").length, 0);
  assert.ok(root.find("span").some(s => s.children.includes("<img onerror=alert(2)>")));
  plot.events.keydown({key: "End", preventDefault() {}});
  assert.equal(plot.attrs["aria-valuenow"], "3");
});

test("single observations, all-null positions and extreme ranges have finite coordinates", () => {
  for (const values of [[0], [null], [-1e308, 1e308]]) {
    const root = new Element();
    page().render(root, {title: "Test", series: ["A"], points: values.map((v, i) => ({x: String(i), y: [v]}))});
    assert.equal(root.find("svg")[0].attrs["aria-valuenow"], String(values.length));
    assert.doesNotMatch(JSON.stringify(root), /NaN|Infinity/);
  }
});

test("the readout retains exact values and narrow or nonnegative ranges have readable axis labels", () => {
  for (const low of [0, 18662500]) {
    const root = new Element();
    const points = [{x: "a", y: [low]}, {x: "b", y: [18662501]}];
    page().render(root, {title: "Size", series: ["A"], points});
    assert.equal(root.find("svg")[0].attrs["aria-valuetext"], "b, A 18662501");
    const labels = root.find("text").slice(0, 5).map(node => Number(node.textContent));
    assert.ok(labels.every(n => n >= 0));
    assert.equal(new Set(labels).size, 5);
  }
});

test("narrow Y ranges keep custom units and label each formatted value once", () => {
  const formatValue = ms => (ms / 1000).toFixed(2);
  for (const [high, expected] of [[1001, ["1.00"]], [1020, ["1.02", "1.01", "1.00"]]]) {
    const root = new Element();
    const points = [{x: "a", y: [1000]}, {x: "b", y: [high]}];
    page().render(root, {title: "Latency", series: ["East"], unit: "s", points}, {formatValue});
    assert.deepEqual(root.find("text").map(n => n.textContent), [...expected, "a", "b"]);
    assert.equal(root.find("svg")[0].attrs["aria-valuetext"], "b, East " + formatValue(high));
  }
});

test("standalone embeds read public datasets independently using the script origin or data-base", async () => {
  const hosts = [{board: "test"}, {board: "other", limit: "0", base: "https://other.test/"}]
    .map(dataset => Object.assign(new Element(), {dataset}));
  const calls = [];
  page(hosts, async (url, opts) => {
    assert.equal(opts.credentials, "omit");
    calls.push(url);
    return {ok: url.includes("other"), status: 404, json: () => data};
  });
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(calls, ["https://service.test/v1/datasets/test?limit=200", "https://other.test/v1/datasets/other?limit=0"]);
  assert.match(hosts[0].textContent, /404/);
  assert.equal(hosts[1].find("path").length, 2);
});
