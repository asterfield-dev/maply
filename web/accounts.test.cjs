// SPDX-License-Identifier: Apache-2.0
const { test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const vm = require("node:vm");

const source = fs.readFileSync(path.join(__dirname, "app/account.js"), "utf8");

// The accounts page as it is drawn for what /api/me says. A word is its key.
function page(me) {
  const nothing = { querySelectorAll: () => [] };
  const drawn = {};
  const context = {
    TODAY: null, LANG: "en", inTg: false, location: {}, addEventListener() {},
    T: (k) => k, TX: {}, esc: (s) => String(s), nameLang: () => "", fwd: () => "", $: (id) => (id === "sheet" ? nothing : null),
    sheet: (title, html) => { drawn.html = html; },
  };
  vm.runInNewContext(source + "\n;ME = " + JSON.stringify(me) + "; drawAccounts();", context);
  return drawn.html;
}
const rows = (html) => html.split('<div class="acct-row').slice(1);
const me = (here) => ({ available: { google: true, telegram: true }, asterfield: "https://a.test/account", account: { telegram: { name: "Anna" }, google: true, here } });

test("a sign-in the Asterfield account does not know is the first thing on the page", () => {
  const got = page(me(["google"]));
  const [first, second, ...rest] = rows(got);
  assert.match(first, /data-unlink="google"/);
  assert.match(first, /acct\.ast_here/);
  assert.match(first, /^ acct-odd"/);
  assert.match(second, /acctAst/);
  assert.equal(rest.length, 0);
  // It says so in its row, and in no paragraph.
  assert.equal(got.split("acct.ast_here").length, 2);
  assert.doesNotMatch(got, /<p class="sh-sub">acct\.ast_here/);
});

test("without one there is the Asterfield account alone", () => {
  const got = page(me());
  assert.equal(rows(got).length, 1);
  assert.doesNotMatch(got, /data-unlink|acct-odd|acct\.ast_here/);
});
