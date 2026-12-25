const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const {test} = require("node:test");
const vm = require("node:vm");

const html = fs.readFileSync(path.join(__dirname, "index.html"), "utf8");
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];

async function preview(response) {
  const elements = {
    form: {elements: {dataset: {}, limit: {options: [], value: "200"}}, checkValidity: () => true},
    "#chart": {}, "#status": {}, pre: {dataset: {}}, section: {hidden: true}, "#copy": {},
  };
  await vm.runInNewContext(script, {
    URLSearchParams, location: new URL("https://board.test/?dataset=demo"),
    document: {querySelector: selector => elements[selector]},
    fetch: async () => response,
    Board: {render(chart, data) { chart.rendered = data.id; }},
  });
  return elements;
}

test("preview renders a dataset and preserves Board API errors", async () => {
  const ok = await preview(Response.json({id: "demo", series: ["East"], points: []}));
  assert.equal(ok["#chart"].rendered, "demo");
  assert.equal(ok.section.hidden, false);
  const missing = await preview(Response.json({error: "dataset not found"}, {status: 404}));
  assert.equal(missing["#chart"].textContent, "dataset not found");
});

for (const [status, body] of [[502, "<html>gateway error</html>"], [429, ""], [200, "<html>login</html>"]]) {
  test(`preview reports HTTP ${status} without exposing non-JSON responses`, async () => {
    const page = await preview(new Response(body, {status}));
    const message = status === 200 ? "Invalid dataset response" : "Cannot load dataset";
    assert.equal(page["#chart"].textContent, `${message} (HTTP ${status}).`);
    assert.equal(page["#chart"].rendered, undefined);
    assert.equal(page["#status"].textContent, "");
    assert.equal(page.section.hidden, true);
  });
}
