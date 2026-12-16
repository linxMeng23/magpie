// #5577: Providers and Routing groups explain the same Stays policy.
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const { strings } = require("./strings.cjs");

const assets = path.resolve(__dirname, "../assets");
const read = (name) => fs.readFileSync(path.join(assets, name), "utf8");

test("the two Stays editors show the documented new-session distribution in every language", () => {
  const app = read("app.js");
  const group = read("plugins/routing/client.js");
  const table = app.match(/const STAYS = \[\n([\s\S]*?)\n\];/)[1].split("\n").map((l) => JSON.parse(l.trim().replace(/,$/, "")));
  const hints = Object.fromEntries(table.map(([mode, , hint]) => [mode, hint]));
  const { files } = strings();
  const langs = { en: {}, ...files[0].dict };
  const routing = ["Quota first", "Least used first", "Use before expiry"];
  const docs = fs.readFileSync(path.resolve(assets, "../../../docs/reference.md"), "utf8");
  assert.match(docs, /With \*Stays: Session\* or \*Strict\* under Quota first, Least used first or\s+Use before expiry, a new conversation goes to the account the fewest other/);
  for (const mode of ["session", "strict"]) {
    for (const [lang, words] of Object.entries(langs)) {
      const hint = lang === "en" ? hints[mode] : words[hints[mode]];
      assert(hint, `${lang} ${mode}: the hint is translated`);
      for (const route of routing) {
        assert(hint.includes(words[route] || route), `${lang} ${mode}: the hint names ${route}`);
      }
    }
    assert.match(hints[mode], /spread new sessions/);
  }
  assert.match(app, /STAYS\.map\(\(x\) => t\(x\[2\]\)\)/, "Providers uses the shared hints");
  assert.match(group, /const AFF_HINT = Object\.fromEntries\(STAYS\.map/, "Routing groups uses the same hints");
  assert.match(group, /aHint\.textContent = t\(AFF_HINT\[v\]/, "the routing group's changed value updates the hint");
});
