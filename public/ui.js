const UI = (() => {
  const esc = (s) =>
    String(s ?? "").replace(
      /[&<>"']/g,
      (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[c],
    );
  const f = (n, d = 4) =>
    !Number.isFinite(n) || n < 0 ? "—" : n.toLocaleString("en-US", { maximumFractionDigits: d });
  const small = (s) => (s ? s.slice(0, 6) + "…" + s.slice(-4) : "—");
  const order = (rows) =>
    rows.slice().sort((a, b) => Number(b.kind === "master") - Number(a.kind === "master"));
  function groups(rows, withMaster) {
    const out = [];
    let pos = 0;
    if (!withMaster && rows[0]?.kind === "master") {
      out.push(rows.slice(0, 1));
      pos = 1;
    }
    for (; pos < rows.length; pos += 24) out.push(rows.slice(pos, pos + 24));
    return out;
  }
  function mark(set, rows, lo, hi, on) {
    if (
      !Number.isInteger(lo) ||
      !Number.isInteger(hi) ||
      Math.min(lo, hi) < 1 ||
      Math.max(lo, hi) > rows.length
    )
      throw Error("序号须在 1 到 " + rows.length + " 之间");
    for (let i = Math.min(lo, hi) - 1; i < Math.max(lo, hi); i++) set[on ? "add" : "delete"](rows[i].address);
  }
  const rewardKeys = ["claimable", "lineage", "sectPay", "vest", "stipend"];
  const pay = (s) => rewardKeys.reduce((n, k) => n + (s[k] > 0 ? s[k] : 0), 0);
  const idle = (s) => !s.err && !s.inQueue && s.stamina > 0 && s.games >= 0 && s.games < 12;
  const select = (rows, mode) =>
    rows.filter(
      (s) =>
        mode === "all" ||
        (mode === "sub" && s.kind !== "master") ||
        (mode === "idle" && idle(s)) ||
        (mode === "pay" && (pay(s) > 0 || s.mine > 0)) ||
        (mode === "balance" && s.kind !== "master" && s.ft > 0),
    );
  return { esc, f, small, order, groups, mark, select, pay, rewardKeys, idle };
})();
if (typeof module !== "undefined") module.exports = UI;
