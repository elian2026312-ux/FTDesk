const assert = require("node:assert/strict");
const UI = require("./public/ui.js");
const seats = Array.from({ length: 73 }, (_, i) => ({
  address: String(i),
  kind: i === 72 ? "master" : "member",
  claimable: i === 10 ? 1 : 0,
  stamina: 1,
  games: 3,
  inQueue: i === 7,
}));
const sorted = UI.order(seats);
assert.equal(sorted[0].kind, "master");
assert.deepEqual(
  UI.groups(sorted, false).map((g) => g.length),
  [1, 24, 24, 24],
);
assert.deepEqual(
  UI.groups(sorted, true).map((g) => g.length),
  [24, 24, 24, 1],
);
let set = new Set();
UI.mark(set, sorted, 5, 15, true);
assert.equal(set.size, 11);
UI.mark(set, sorted, 8, 4, false);
assert.equal(set.size, 7);
assert.throws(() => UI.mark(set, sorted, 0, 100, true));
assert.equal(UI.select(sorted, "idle").length, 72);
assert.equal(UI.select(sorted, "pay")[0].address, "10");
assert.equal(UI.select(sorted, "none").length, 0);
assert.equal(UI.select(sorted, "sub").length, 72);
assert.equal(UI.f(-1), "—");
assert.equal(UI.f(undefined), "—");
assert.equal(UI.f(0), "0");
assert.ok(!UI.esc("<x>").includes("<"));
console.log("pass: 73 accounts, grouped, contiguous, idle, recoverable and missing data");
