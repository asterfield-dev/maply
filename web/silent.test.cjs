// SPDX-License-Identifier: Apache-2.0
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "app/silent.js"), "utf8");
const account = fs.readFileSync(path.join(__dirname, "app/account.js"), "utf8");
const START = "/auth/asterfield/start?silent=1&return_to=";

// What a browser keeps. A storage that refuses throws, as it does in a browser that blocks it.
function storage(refuses) {
  const kept = new Map();
  return {
    getItem(k) { if (refuses === "all") throw new Error("denied"); return kept.has(k) ? kept.get(k) : null; },
    setItem(k, v) { if (refuses) { if (refuses === "silently") return; throw new Error("quota"); } kept.set(k, String(v)); },
    removeItem(k) { kept.delete(k); },
  };
}
function browser(opts = {}) {
  return { localStorage: storage(opts.refuses), sessionStorage: storage(), now: 1.8e12 };
}
// Opens a page in the browser and says where silent.js sends it, null when nowhere.
function open(b, at, opts = {}) {
  const u = new URL(at, "https://maply.test"), heard = {};
  let to = null;
  const window = {};
  window.top = opts.framed ? {} : window;
  const context = {
    window, localStorage: b.localStorage, sessionStorage: b.sessionStorage, Promise, encodeURIComponent, setTimeout: () => {},
    Date: { now: () => b.now }, Math, String,
    document: { prerendering: !!opts.prerendering, addEventListener: (k, f) => { heard[k] = f; } },
    location: { href: u.href, pathname: u.pathname, search: u.search, hash: u.hash, replace: (x) => { to = x; } },
  };
  vm.runInNewContext(source, context);
  if (opts.prerendering) { assert.equal(to, null); heard.prerenderingchange(); }
  // The game waits exactly when the page is about to go.
  assert.equal(!!window.SILENT, to !== null);
  return to;
}

test("it goes for the sign-in, and the way back has the path, the query and the fragment", () => {
  for (const at of ["/", "/today", "/days", "/days/14?lang=uk", "/top", "/me", "/play?c=K7QF&x=a%20b", "/party/K7QFABCD", "/p/oksana", "/u/oksana?x=1#photo"]) {
    const to = open(browser(), at);
    assert.ok(to.startsWith(START), at);
    const u = new URL(to, "https://maply.test");
    assert.equal(u.searchParams.get("return_to") + u.hash, at);
  }
});

test("it goes once in an hour, so it never goes round in a circle", () => {
  const b = browser();
  assert.ok(open(b, "/"));
  for (const later of [0, 1, 60e3, 59 * 60e3]) { b.now = 1.8e12 + later; assert.equal(open(b, "/today"), null); }
  b.now = 1.8e12 + 61 * 60e3;
  assert.ok(open(b, "/"));
  // A clock that was put back keeps nobody out for longer, nor lets anybody go twice.
  b.now -= 30 * 60e3;
  assert.equal(open(b, "/"), null);
  b.now -= 864e5;
  assert.ok(open(b, "/"));
});

test("where the time cannot be kept, it does not go", () => {
  for (const refuses of ["all", "writing", "silently"]) assert.equal(open(browser({ refuses }), "/"), null, refuses);
});

test("it does not go in Telegram, which has its own sign-in", () => {
  assert.equal(open(browser(), "/today#tgWebAppData=x&tgWebAppVersion=8.0&tgWebAppPlatform=ios"), null);
  assert.equal(open(browser(), "/play?tgWebAppStartParam=p1"), null);
  // After a reload inside the app the address has nothing of it any more: telegram-web-app.js keeps it for the tab.
  const b = browser();
  b.sessionStorage.setItem("__telegram__initParams", '{"tgWebAppPlatform":"ios"}');
  assert.equal(open(b, "/today"), null);
  b.sessionStorage.setItem("__telegram__initParams", '{"_path":"photo"}');
  assert.ok(open(b, "/today"));
  assert.equal(open(browser(), "/", { framed: true }), null);
});

test("it does not take away what a sign-in has just said, nor an address it could not bring back", () => {
  for (const at of ["/?auth=cancelled", "/days?x=1&auth=ok", "/#link=ticket", "/play?c=" + "a".repeat(600)]) {
    const b = browser();
    assert.equal(open(b, at), null, at);
    // And the next page may still go.
    assert.ok(open(b, "/"), at);
  }
});

test("a page drawn ahead of its visit waits for the visit", () => {
  assert.ok(open(browser(), "/", { prerendering: true }));
});

// accountBoot() of account.js on a page at `at`, with what /api/me says. goes is what silent.js does when it is loaded,
// and b the browser.
async function boot(at, me, opts = {}) {
  const u = new URL(at, "https://maply.test"), did = [], b = opts.b || browser();
  const window = { SILENT: opts.leaving };
  const context = {
    window, localStorage: b.localStorage, inTg: !!opts.inTg, SITE: true, URLSearchParams, Promise, addEventListener() {},
    location: { pathname: u.pathname, search: u.search, hash: u.hash },
    history: { replaceState: (_, __, to) => did.push("address " + to) },
    get: async (p) => { did.push("GET " + p); return me; }, reply: async (r) => r,
    document: {
      querySelector: (q) => { assert.equal(q, 'link[rel="silent"]'); return { href: "/silent.js?v=1" }; },
      createElement: () => ({}),
      head: { appendChild: (s) => { did.push("script " + s.src); window.SILENT = opts.goes; s.onload(); } },
    },
  };
  vm.runInNewContext(account, context);
  const done = context.accountBoot().then(() => did.push("game"));
  await new Promise((r) => setTimeout(r, 5));
  return { did, done };
}
const never = new Promise(() => {});

test("the game waits while the page is on its way to a sign-in, and is there when it did not go", async () => {
  assert.deepEqual((await boot("/", {}, { leaving: never })).did, []);
  assert.deepEqual((await boot("/", { account: null, silent: true }, { goes: never })).did, ["GET /api/me", "script /silent.js?v=1"]);
  assert.deepEqual((await boot("/", { account: null, silent: true })).did, ["GET /api/me", "script /silent.js?v=1", "game"]);
});

test("nobody else waits for anything: signed in, a guest, in Telegram", async () => {
  assert.deepEqual((await boot("/", { account: { telegram: null } })).did, ["GET /api/me", "game"]);
  assert.deepEqual((await boot("/", { account: null, asterfield: "https://a.test/account" })).did, ["GET /api/me", "game"]);
  assert.deepEqual((await boot("/", null, { inTg: true })).did, ["game"]);
  // How a sign-in ended is said first.
  assert.deepEqual((await boot("/days?auth=expired", { account: null, silent: true })).did, ["address /days", "GET /api/me", "game"]);
});

test("the hour is over once somebody is in, and not before", async () => {
  const b = browser();
  assert.ok(open(b, "/"));
  for (const me of [{ account: null }, { account: null, silent: true }, null]) {
    await boot("/", me, { b });
    assert.equal(open(b, "/"), null);
  }
  await boot("/?auth=ok", { account: { telegram: null } }, { b });
  assert.ok(open(b, "/"));
  // Where nothing is kept there is nothing to take away, and the game begins.
  const refuses = browser();
  refuses.localStorage.removeItem = () => { throw new Error("denied"); };
  assert.ok((await boot("/", { account: { telegram: null } }, { b: refuses })).did.includes("game"));
});

test("a fragment outlives the result of a sign-in, and a ticket does not", async () => {
  assert.equal((await boot("/u/oksana?x=a%20b&y&auth=ok#photo", {})).did[0], "address /u/oksana?x=a%20b&y#photo");
  assert.equal((await boot("/?auth=ok#link=abc", {})).did[0], "address /");
});
