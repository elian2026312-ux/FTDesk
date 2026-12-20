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
const fs = require('node:fs');
const shell=fs.readFileSync('./public/index.html','utf8'), script=fs.readFileSync('./public/app.js','utf8');
for(const id of ['topUp','autoGas','autoSweep','autoClaim']) assert.ok(!new RegExp(`<input[^>]*id="${id}"[^>]*checked`).test(shell),id);
assert.ok(!shell.includes('data-all'));
assert.ok(shell.includes('id="groupTag"') && script.includes('$("#groupTag").textContent') && script.includes('location.port'), 'visible group label & port');
assert.ok(shell.includes('./FTDesk -import') && shell.includes('\\FTDesk.exe -import') && !shell.includes('funtang-bot') && !shell.includes('终端导入完成'), 'import outside the dashboard');
for(const id of ['authorizationPassword','recoveryAddress','securityMode'])assert.ok(shell.includes(`id="${id}"`),id);
assert.ok(script.includes('api("session"') && !script.includes('searchParams.get("t")') && !script.includes('localStorage.') && !script.includes('sessionStorage.setItem("tok"'));
assert.ok(script.includes('"execute", { ticket, password }'));
console.log('pass: spending defaults off, explicit selection, session exchange, independent confirmation');
assert.ok(script.includes('if (requestToken !== token || waiting)') && script.includes('if (waiting) return;'), 'ignore stale poll failures on auth rotation');
assert.ok(script.includes('r.status === 401') && script.includes('document.body.replaceChildren(notice)') && script.includes('state = null;'), 'clear the whole expired wallet view');
