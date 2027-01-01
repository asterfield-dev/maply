// SPDX-License-Identifier: Apache-2.0
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "app/ready.js"), "utf8");

// Where a page opened at `at` goes on to, or null when it stays. own is the address it names as its own.
function goesTo(at, own, platform = "unknown") {
  let to = null, ready = 0;
  const u = new URL(at);
  const Telegram = { WebApp: { platform, isVersionAtLeast: () => false, ready() { ready++; }, expand() {} } };
  const location = { host: u.host, pathname: u.pathname, search: u.search, hash: u.hash, replace: (x) => { to = x; } };
  const document = { querySelector: (q) => (own && q === 'link[rel="canonical"]' ? { href: own } : null) };
  vm.runInNewContext(source, { window: { Telegram }, Telegram, location, document, URL });
  assert.equal(ready, platform === "unknown" ? 0 : 1);
  return to;
}

test("a browser goes on from the old address of a button's page, with its query and fragment", () => {
  assert.equal(goesTo("https://old.test/", "https://maply.test/"), "https://maply.test/");
  assert.equal(goesTo("https://old.test/#link=abc", "https://maply.test/"), "https://maply.test/#link=abc");
  assert.equal(goesTo("https://old.test/today?auth=ok", "https://maply.test/today"), "https://maply.test/today?auth=ok");
  assert.equal(goesTo("https://old.test/play?mode=classic#x", "https://maply.test/play"), "https://maply.test/play?mode=classic#x");
});

test("in Telegram the app stays at the address the button opened", () => {
  for (const p of ["/", "/today", "/play"]) assert.equal(goesTo("https://old.test" + p + "#tgWebAppData=x", "https://maply.test" + p, "ios"), null);
});

test("nobody is sent from the address of now, from another page or by a page that names none", () => {
  assert.equal(goesTo("https://maply.test/today", "https://maply.test/today"), null);
  // The redirect rule answers this one: with both, a browser that kept an old redirect could go round for ever.
  assert.equal(goesTo("https://old.test/days", "https://maply.test/days"), null);
  assert.equal(goesTo("http://127.0.0.1:8399/", null), null);
});
