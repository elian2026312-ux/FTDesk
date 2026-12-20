(() => {
  "use strict";
  const $ = (q) => document.querySelector(q),
    $$ = (q) => Array.from(document.querySelectorAll(q)),
    { esc, f, small } = UI;
  const zero = "0x" + "0".repeat(40),
    stamp = (n) => new Date(n * 1000).toLocaleTimeString("zh-CN", { hour12: false });
  let token = new URLSearchParams(location.hash.slice(1)).get("start") || "";
  history.replaceState(null, "", location.pathname);
  // A reload must never recover a wallet session from Web Storage.
  addEventListener("beforeunload", (e) => {
    if (state?.job || (state && !state.locked)) {
      e.preventDefault();
      e.returnValue = true;
    }
  });
  let state,
    rows = [],
    groups = [],
    tab = "play",
    rounds = 1,
    last = "",
    sig = "",
    lastTeam,
    polling = false,
    retry = false,
    connected = false,
    waiting = false,
    drag,
    anchor = {},
    timer,
    plan;
  const sets = { play: new Set(), setup: new Set() },
    logs = [];
  let logSeq = 0,
    paused = false;
  function toast(msg, bad = false) {
    const el = $("#toast");
    el.className = bad ? "bad" : "";
    el.textContent = msg;
    el.hidden = false;
    clearTimeout(timer);
    timer = setTimeout(() => (el.hidden = true), bad ? 6600 : 3000);
  }
  async function api(route, body) {
    const init = {
      headers: { "X-Token": token },
      cache: "no-store",
      signal: AbortSignal.timeout(body === undefined ? 12000 : 65000),
    };
    if (body !== undefined) {
      init.method = "POST";
      init.headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(body);
    }
    const r = await fetch("/api/" + route, init);
    if (r.status === 401) throw Error("会话已失效");
    const j = await r.json();
    if (!r.ok || !j.ok) throw Error(j.error || "请求失败");
    if (["session", "unlock", "lock"].includes(route)) {
      if (!j.data?.session) throw Error("本地会话更新失败");
      token = j.data.session;
      if (route === "lock") {
        sets.play.clear();
        sets.setup.clear();
        memory.clear();
        sig = "";
        logs.length = 0;
        $("#log").textContent = "";
      }
    }
    return j.data;
  }
  async function act(route, body, success) {
    if (waiting) return;
    waiting = true;
    buttons();
    try {
      const x = await api(route, body);
      if (success) toast(success);
      return x ?? true;
    } catch (ex) {
      toast(ex.message, true);
      return false;
    } finally {
      waiting = false;
      poll();
      buttons();
    }
  }
  function switchTab(name) {
    tab = name;
    for (const b of $$("[data-tab]")) {
      b.classList.toggle("on", b.dataset.tab === name);
      $("#" + b.dataset.tab).hidden = b.dataset.tab !== name;
    }
    $("#gate").hidden = !state?.locked;
    window.scrollTo(0, 0);
  }
  $$("[data-tab]").forEach((b) => (b.onclick = () => switchTab(b.dataset.tab)));
  const memory = new Map();
  const store = {
    get: (key, fallback) => memory.get(key) ?? fallback,
    set: (key, value) => memory.set(key, value),
  };
  function showLogs() {
    if (paused) return;
    const el = $("#log"),
      old = el.scrollTop;
    el.innerHTML =
      logs
        .map(
          (s) =>
            `<div class="${/异常|不足|失败|未确认|出错|拒绝/.test(s) ? "bad" : ""}">${esc(s).replace(/^(\d\d:\d\d:\d\d)/, "<time>$1</time>")}</div>`,
        )
        .join("") || "<div>等待本次会话的执行记录…</div>";
    el.scrollTop = $("#follow").checked ? el.scrollHeight : old;
    $("#logCount").textContent = logs.length + " 条 · 最近 200 条";
  }
  $("#pauseLog").onclick = () => {
    paused = !paused;
    $("#pauseLog").textContent = paused ? "继续显示" : "暂停显示";
    showLogs();
  };
  $("#clear").onclick = () => {
    logs.length = 0;
    $("#log").textContent = "";
    $("#logCount").textContent = "已清屏";
  };
  $("#export").onclick = () => {
    if (!confirm("日志可能包含地址、交易记录和余额。仅供本机核对，请勿转发。")) return;
    const a = document.createElement("a");
    a.href = URL.createObjectURL(new Blob([logs.join("\n")], { type: "text/plain" }));
    a.download = "FT-session.txt";
    a.click();
    setTimeout(() => URL.revokeObjectURL(a.href), 1500);
  };
  function setRound(n) {
    rounds = n;
    $$("[data-v]").forEach((b) => b.classList.toggle("on", +b.dataset.v === n));
    $("#defaultRounds").value = String(n);
    estimate();
  }
  $$("[data-v]").forEach(
    (b) =>
      (b.onclick = () => {
        setRound(+b.dataset.v);
        persist();
      }),
  );
  function persist() {
    if (!last) return;
    store.set(last, {
      play: [...sets.play],
      setup: [...sets.setup],
      rounds,
      size: +$("#size").value,
      goal: +$("#goal").value,
      mode: $("#mode").value,
    });
  }
  function loadPrefs(key) {
    last = key;
    const st = state.settings,
      p = store.get(key, {});
    for (const k of ["play", "setup"]) sets[k] = new Set(Array.isArray(p[k]) ? p[k] : []);
    $("#interval").value = st.interval;
    $("#sect").value = st.sectStart;
    $("#ftTarget").value = st.ftTarget;
    $("#gasTarget").value = st.gasTarget;
    $("#size").value = p.size || 24;
    $("#goal").value = p.goal || 12;
    $("#mode").value = p.mode === "together" ? "together" : "flexible";
    const n = p.rounds || st.rounds;
    setRound([1, 6, 12].includes(n) ? n : 1);
  }
  for (const id of ["size", "goal", "mode"])
    $("#" + id).onchange = () => {
      persist();
      estimate();
    };
  function estimate() {
    const strict = $("#mode").value === "together";
    for (const id of ["autoClaim", "autoSweep", "autoGas", "size"]) $("#" + id).disabled = strict;
    for (const id of ["autoClaim", "autoSweep", "autoGas"]) {
      const el = $("#" + id);
      if (strict && !el.dataset.held) {
        el.dataset.held = el.checked ? "yes" : "no";
        el.checked = false;
      } else if (!strict && el.dataset.held) {
        el.checked = el.dataset.held === "yes";
        delete el.dataset.held;
      }
    }
    if (strict) $("#size").value = 24;
    const a = rows.filter((x) => sets.play.has(x.address) && (state?.settings.masterPlay || x.kind !== "master"));
    const limit = a.length * rounds * 90;
    const subs = a.filter((s) => s.kind !== "master");
    const first = subs.every((s) => Number.isFinite(s.ft) && s.ft >= 0 && !s.err)
      ? f(
          subs.reduce((n, s) => n + Math.max(0, 90 - s.ft), 0),
          6,
        ) + " FT"
      : "待刷新";
    const cash = $("#topUp").checked ? `首轮预计补 ${first}（按余额）` : "不自动补 FT";
    const warn = strict
      ? `等齐打 · ${subs.length}/24 小号 · ${state?.team ? "须核验 V2 委托和名册" : "未连接 V2 队伍"} · 主号付 Gas，等空队列，不拆单。`
      : "普通模式 · " + ($("#autoGas").checked ? "按需补 Gas（每号每场 ≤ 0.05 DAI）" : "自行准备 Gas") + "。";
    $("#estimate").textContent =
      warn +
      (a.length
        ? ` ${cash} · 开跑累计上限 ${f(limit, 0)} FT（不预存，另计 Gas）。`
        : " 请勾选账号，点击操作先预览。");
    buttons();
  }
  function pickInfo() {
    for (const [k, id] of [
      ["play", "picked"],
      ["setup", "setupPicked"],
    ])
      $("#" + id).textContent = `已选 ${sets[k].size} / ${rows.length}`;
    const c = $("#checkAll");
    c.checked = rows.length > 0 && sets.play.size === rows.length;
    c.indeterminate = sets.play.size > 0 && sets.play.size < rows.length;
    estimate();
  }
  function syncPick(k) {
    const set = sets[k];
    for (const el of $$((k === "play" ? "#rows" : "#setupRows") + " [data-i]")) {
      el.checked = set.has(rows[+el.dataset.i].address);
      el.closest("tr").classList.toggle("selected", el.checked);
    }
    pickInfo();
    persist();
  }
  function choose(k, mode) {
    sets[k] = new Set(UI.select(rows, mode).map((s) => s.address));
    anchor[k] = null;
    syncPick(k);
  }
  for (const [k, id, prefix] of [
    ["play", "pickPlay", ""],
    ["setup", "pickSetup", "s"],
  ]) {
    $("#" + id).onclick = (ev) => {
      const m = ev.target.closest("[data-pick]")?.dataset.pick;
      if (m) choose(k, m);
    };
    $("#" + prefix + "range").onclick = () => {
      try {
        UI.mark(sets[k], rows, +$("#" + prefix + "lo").value, +$("#" + prefix + "hi").value, true);
        syncPick(k);
      } catch (e) {
        toast(e.message, true);
      }
    };
    const box = k === "play" ? $("#rows") : $("#setupRows");
    box.onclick = (ev) => {
      const b = ev.target.closest("button,input");
      if (!b) return;
      const d = b.dataset;
      if ("groupOn" in d || "groupOff" in d) {
        const g = groups[+(d.groupOn ?? d.groupOff)];
        for (const r of g) sets[k]["groupOn" in d ? "add" : "delete"](r.address);
        syncPick(k);
      }
      if ("i" in d) {
        const pos = +d.i + 1;
        if (drag?.moved) {
          ev.preventDefault();
          setTimeout(() => syncPick(k));
          return;
        }
        UI.mark(sets[k], rows, ev.shiftKey && anchor[k] ? anchor[k] : pos, pos, b.checked);
        anchor[k] = pos;
        syncPick(k);
      }
    };
    box.addEventListener("pointerdown", (e) => {
      const t = e.target.closest("input[data-i]");
      if (t && !e.shiftKey) drag = { k, pos: +t.dataset.i + 1, on: !t.checked };
    });
    box.addEventListener("pointerover", (e) => {
      const t = e.target.closest("input[data-i]");
      if (e.buttons === 1 && t && drag?.k === k && +t.dataset.i + 1 !== drag.pos) {
        drag.moved = true;
        UI.mark(sets[k], rows, drag.pos, +t.dataset.i + 1, drag.on);
        syncPick(k);
      }
    });
  }
  window.addEventListener("pointerup", () => setTimeout(() => (drag = null)));
  window.addEventListener("pointercancel", () => (drag = null));
  $("#checkAll").onchange = (e) => choose("play", e.target.checked ? "all" : "none");
  $("#first").onclick = () => {
    const n = +$("#firstN").value;
    if (!rows.length || !Number.isInteger(n) || n < 1) return toast("请输入正确的账号数量", true);
    sets.play = new Set(rows.slice(0, n).map((x) => x.address));
    syncPick("play");
  };
  function copy(a, full = false) {
    return a && a !== zero
      ? `<button class="copy" data-copy="${esc(a)}" title="${esc(a)}">${esc(full ? a : small(a))}</button>`
      : "—";
  }
  const kv = (n, a) => `<div class="kv"><span>${esc(n)}</span>${copy(a, true)}</div>`;
  function renderTables() {
    if (drag?.moved) return;
    const sn = state.snap,
      meta = UI.order(state.meta || []),
      fresh = new Map((sn.seats || []).map((v) => [v.address, v]));
    rows = meta.map((m) => ({ ...fresh.get(m.address), ...m }));
    const m = meta.find((x) => x.kind === "master");
    const key = "desk:" + (m?.address || "new") + ":" + state.chainId;
    if (last !== key) loadPrefs(key);
    const valid = new Set(rows.map((x) => x.address));
    for (const set of Object.values(sets)) for (const a of set) if (!valid.has(a)) set.delete(a);
    groups = UI.groups(rows, state.settings.masterPlay);
    const mark = JSON.stringify([rows, state.team, state.settings.masterPlay]);
    if (mark === sig) {
      pickInfo();
      return;
    }
    sig = mark;
    for (const k of ["play", "setup"]) {
      const play = k === "play";
      let i = 0,
        no = 0,
        html = "";
      for (const [gi, g] of groups.entries()) {
        const separate = !state.settings.masterPlay && g[0].kind === "master";
        if (!separate)
          html += `<tr class="group"><td colspan="${play ? 11 : 10}"><div class="heading"><b>第 ${++no} 组 · ${g.length}/24 个账号</b><span><button class="mini" data-group-on="${gi}">选本组</button><button class="mini" data-group-off="${gi}">取消本组</button></span></div></td></tr>`;
        for (const s of g) {
          const sel = sets[k].has(s.address),
            isMaster = s.kind === "master",
            r = i++,
            tag = s.err
              ? "读取异常"
              : !fresh.has(s.address)
                ? "读取中"
                : s.inQueue
                  ? "排队中"
                  : s.games >= 12
                    ? "打满"
                    : s.stamina <= 0
                      ? "无体力"
                      : separate
                        ? "不参赛"
                        : "空闲";
          const del =
            s.delegation == null || s.delegation === "?"
              ? "—"
              : !s.delegation
                ? "未委托"
                : state.team && state.team.toLowerCase() === s.delegation.toLowerCase()
                  ? "本队"
                  : "外部";
          const known = UI.rewardKeys.some((key) => s[key] >= 0);
          html += `<tr class="${sel ? "selected" : ""}"><td><input type="checkbox" aria-label="选择第 ${i} 号" data-i="${r}" ${sel ? "checked" : ""}></td><td><b>${i}. ${esc(s.label)}${isMaster ? " · 主" : ""}</b>${copy(s.address)}</td>`;
          html += play
            ? `<td class="${s.err ? "bad" : tag === "空闲" ? "mint" : "dim"}" title="${esc(s.err)}">${tag}</td><td>${f(s.games)}/12</td><td>${f(s.stamina)}</td><td>${f(s.ft)}</td><td>${f(s.dai)}</td><td>${f(s.claimable)}</td><td>${f(s.lineage)}</td><td>${known ? f(UI.pay(s)) : "—"}</td><td><button class="mini" data-action="play" data-one="${r}" ${separate ? "data-inactive" : ""}>打</button><button class="mini" data-action="claim" data-one="${r}">收</button></td>`
            : `<td>${isMaster ? "主号" : "队员"}</td><td>${s.rosterKnown ? (s.enrolled ? "是" : "否") : "—"}</td><td title="${esc(s.delegation)}">${del}</td><td>${f(s.approved, 2)}</td><td>${s.master === zero ? "未绑定" : copy(s.master)}</td><td>${f(s.sect, 0)}</td><td>${f(s.disciples, 0)}</td><td><button data-edit="rename" data-row="${r}" class="mini">改名</button>${isMaster ? "" : `<button data-edit="master" data-row="${r}" class="mini">设主</button><button data-edit="remove" data-row="${r}" class="mini danger">删</button>`}</td>`;
          html += "</tr>";
        }
      }
      if (!html)
        html = `<tr><td colspan="${play ? 11 : 10}" class="dim">暂无账号 · 请在设置查看终端导入说明</td></tr>`;
      $(play ? "#rows" : "#setupRows").innerHTML = html;
    }
    $("#payRows").innerHTML = rows
      .map(
        (s) =>
          `<tr><td>${esc(s.label)}</td>${["claimable", "lineage", "sectPay", "vest", "stipend", "mine", "banners", "active"].map((k) => `<td>${f(s[k])}</td>`).join("")}</tr>`,
      )
      .join("");
    $("#imports").innerHTML = rows.map((s) => kv(s.index < 0 ? "单独导入" : "i = " + s.index, s.address)).join("");
    $("#contracts").innerHTML = Object.entries({ ...state.contracts, 主号: m?.address, 委托目标: state.team })
      .map(([key, v]) => kv(key, v))
      .join("");
    pickInfo();
  }
  function metrics() {
    const s = state.snap,
      m = rows.find((x) => x.kind === "master");
    const sum = (k) => (rows.length && rows.every((x) => x[k] >= 0) ? rows.reduce((a, v) => a + v[k], 0) : null);
    const values = [
      ["主号 FT", f(m?.ft)],
      ["主号 Gas · DAI", f(m?.dai)],
      ["当前局", s.gameId || "—"],
      ["已入座", (s.waiting || "—") + "/24"],
      ["可领 FT · 已知", rows.some((x) => x.claimable >= 0) ? f(rows.reduce((n, x) => n + UI.pay(x), 0)) : "—"],
      ["全队 FT", f(sum("ft"))],
      ["全队 DAI", f(sum("dai"))],
      ["今日总场", f(sum("games"))],
      ["剩余体力", f(sum("stamina"))],
      ["活跃 / 总旗帜", f(sum("active")) + " / " + f(sum("banners"))],
    ];
    $("#stats").innerHTML = values
      .map(([name, value]) => `<div class="metric">${name}<b>${esc(value)}</b></div>`)
      .join("");
    $("#snapshot").textContent = s.ready
      ? `链上快照 ${stamp(s.updated)} · 报名 ${f(s.fee)} FT · ${f(s.gasGwei, 1)} Gwei`
      : "链上数据加载中";
    const left = Math.max(0, Math.round((s.resetIn || 0) - (Date.now() / 1000 - s.updated)));
    $("#reset").textContent = s.ready
      ? "体力重置 " +
        [Math.floor(left / 3600), Math.floor((left % 3600) / 60)].map((n) => String(n).padStart(2, "0")).join(":")
      : "正在读取区块";
    $("#masterTag").textContent = "主号 " + small(m?.address);
    $("#block").textContent = s.ready ? "区块 " + f(s.block, 0) : s.err ? "链未连通" : "连接中";
    if (!s.ready && (state.offline || state.locked)) {
      $("#reset").textContent = state.offline ? "离线模式" : "等待手动刷新";
      $("#snapshot").textContent = state.offline ? "离线核对名册，不查询余额" : "已锁定 · 手动刷新才会向节点发送地址";
      $("#block").textContent = state.offline ? "离线" : "暂无快照";
    }
  }
  function buttons() {
    const busy = !connected || waiting || !!state?.job;
    const locked = !state || state.locked || state.readOnly;
    const strict = $("#mode").value === "together";
    $$("[data-action]").forEach((b) => (b.disabled = busy || b.hasAttribute("data-inactive")));
    if (strict) {
      $$("[data-action=play][data-one]").forEach((b) => (b.disabled = true));
      const incomplete =
        sets.play.size !== 24 || !state?.team || rows.some((s) => sets.play.has(s.address) && s.kind === "master");
      if (incomplete) {
        $("#btnRun").disabled = true;
        $("#btnAuto").disabled = true;
      }
    }
    $$("[data-edit]").forEach((b) => (b.disabled = busy || locked));
    for (const id of ["saveSettings", "checkTeam", "detach", "masterPlay"])
      $("#" + id).disabled = busy || state?.readOnly || (locked && ["checkTeam", "detach"].includes(id));
    $$("[data-refresh]").forEach((b) => (b.disabled = waiting || !!state?.offline || !connected));
    $("#derive").disabled = busy || locked || !state?.hasMnemonic;
    $("#reloadVault").disabled = busy || !locked || state?.readOnly;
    $("#lockNow").disabled = busy || locked;
    $("#execute").disabled = busy || locked || !plan?.ticket;
  }
  function render() {
    const s = state,
      j = s.job;
    $("#groupTag").textContent = `账号组：${s.group} ｜ 本机端口：${location.port || "80"}`;
    $("#securityMode").textContent = s.offline
      ? "RC3.1 · 离线只读 · 不连接节点"
      : s.readOnly
        ? "RC3.1 · 只读 · 禁止解锁、签名和广播"
        : "RC3.1 · 实付模式 · 一次确认授权整批，主号可能代付";
    $("#securityMode").className = s.readOnly ? "mint" : "warn";
    $("#limits").textContent = s.readOnly
      ? "切换模式须退出后重新启动。启动链接只用一次，请勿刷新或转发。"
      : `${s.used} · 无任务时空闲 5 分钟锁定。不要刷新或关闭任务页。`;
    $("#offline").hidden = !s.snap.err || s.offline || (s.locked && s.snap.err.includes("已锁定"));
    $("#offline").textContent = s.snap.err ? "链上连接异常，余额可能过期。请刷新后再操作。" : "";
    $("#lock").textContent = s.exists ? (s.locked ? "已锁定" : "已解锁") : "未导入";
    $("#lock").className = "chip " + (s.locked ? "warn" : "mint");
    $("#gate").hidden = !s.locked;
    $("#unlock").hidden = !s.exists || s.readOnly;
    $("#gateLabel").textContent = s.exists ? "密钥库已锁定" : "尚未导入账号";
    $("#vaultPath").textContent = s.vaultPath;
    $("#masterPlay").checked = s.settings.masterPlay;
    $("#progress").hidden = !j;
    $("#logStatus").textContent = j ? j.kind + "中" : s.locked ? "只读 · 已锁定" : "就绪";
    if (j) {
      $("#jobInfo").textContent = `${j.kind} ${j.done}/${j.total} ${j.note || ""}`;
      $("#jobFill").max = j.total;
      $("#jobFill").value = j.done;
    }
    if (s.team !== lastTeam) {
      $("#teamAddress").value = s.team || "";
      lastTeam = s.team;
    }
    $("#teamBadge").textContent = s.team ? "已记录 · " + small(s.team) : "独立钱包模式";
    $("#deriveHint").textContent = s.locked
      ? "解锁后可继续派生"
      : s.hasMnemonic
        ? "支持按序号派生"
        : "当前密钥库没有助记词";
    renderTables();
    metrics();
    buttons();
  }
  async function poll() {
    if (!token) return;
    if (waiting) return;
    if (polling) {
      retry = true;
      return;
    }
    polling = true;
    const requestToken = token;
    try {
      const next = await api("state?since=" + logSeq);
      if (requestToken !== token) {
        retry = true;
        return;
      }
      state = next;
      connected = true;
      if (state.logs?.length || !logSeq) {
        logs.push(...(state.logs || []).map((x) => x.msg.replace(/([?&]t=)[^\s]+/g, "$1***")));
        if (logs.length > 200) logs.splice(0, logs.length - 200);
        showLogs();
      }
      logSeq = state.logSeq;
      render();
    } catch (err) {
      if (requestToken !== token || waiting) {
        retry = true;
        return;
      }
      connected = false;
      if (err.message.includes("失效")) {
        token = "";
        plan = null;
        mutation = null;
        state = null;
        rows = [];
        groups = [];
        anchor = {};
        drag = lastTeam = null;
        sig = last = "";
        sets.play.clear();
        sets.setup.clear();
        memory.clear();
        logs.length = 0;
        clearTimeout(timer);
        $$("input").forEach((el) => (el.value = ""));
        // Discard the entire view, including hidden tabs, account attributes and dialogs.
        const notice = document.createElement("main");
        notice.setAttribute("role", "alert");
        notice.textContent = "会话已失效 · 已清空本页。请先核实任务和交易状态，再从本机重启。";
        document.body.replaceChildren(notice);
        return;
      }
      $("#offline").hidden = false;
      $("#offline").textContent = "无法获取本机状态：" + err.message;
      $("#lock").textContent = "连接失败";
      buttons();
    } finally {
      polling = false;
      if (retry) {
        retry = false;
        setTimeout(poll, 100);
      }
    }
  }
  $("#unlock").onsubmit = async (ev) => {
    ev.preventDefault();
    const password = $("#pw").value;
    $("#pw").value = "";
    if (password) await act("unlock", { password }, "已解锁");
  };
  $("#lockNow").onclick = () => act("lock", {}, "已锁定");
  $("#toImport").onclick = () => {
    switchTab("setup");
    $("#importHelp").open = true;
  };
  $("#reloadVault").onclick = () => act("reload", {}, "已重读本组名册，请手动刷新链上数据");
  $("#derive").onclick = () => {
    const start = $("#start").value,
      count = +$("#count").value,
      label = $("#prefix").value.trim();
    if (
      !Number.isInteger(count) ||
      count < 1 ||
      count > 200 ||
      (start !== "" && (!Number.isInteger(+start) || +start < 0))
    )
      return toast("检查派生起点和数量", true);
    if (
      confirm(
        `从${start === "" ? "已有末尾" : "序号 " + start}派生 ${count} 个账号？重复地址跳过，结果加密保存在本机。`,
      )
    )
      act("derive", { start: start === "" ? null : +start, count, label }, "派生完成，重复地址已跳过");
  };
  for (let n = 0; n < 24; n++) $("#sect").add(new Option(`宗门 ${n}`, n));
  function settings() {
    return {
      interval: +$("#interval").value,
      rounds: +$("#defaultRounds").value,
      ftTarget: +$("#ftTarget").value,
      gasTarget: +$("#gasTarget").value,
      sectStart: +$("#sect").value,
      masterPlay: $("#masterPlay").checked,
    };
  }
  $("#masterPlay").onchange = async (e) => {
    const active = e.target.checked;
    if (active && !confirm("启用后，勾选主号时将允许它付费参赛。确认开启？")) {
      e.target.checked = false;
      return;
    }
    await act("settings", { ...state.settings, masterPlay: active }, "参赛开关已保存");
  };
  $("#saveSettings").onclick = async () => {
    const data = settings();
    if (await act("settings", data, "参数已保存")) {
      setRound(data.rounds);
      persist();
    }
  };
  let mutation;
  function recheck(title, route, body, success) {
    if (!state || state.locked || waiting || state.job) return;
    mutation = { route, body, success };
    $("#metaTitle").textContent = title;
    $("#metaTarget").textContent = body.address || state.team;
    $("#metaPw").value = "";
    $("#metadataDialog").showModal();
    $("#metaCancel").focus();
  }
  $("#metaCancel").onclick = () => $("#metadataDialog").close();
  $("#metadataDialog").onclose = () => {
    mutation = null;
    $("#metaPw").value = "";
  };
  $("#metaOK").onclick = () => {
    const password = $("#metaPw").value;
    if (!mutation || !password) return;
    const { route, body, success } = mutation;
    mutation = null;
    $("#metaPw").value = "";
    $("#metadataDialog").close();
    act(route, { ...body, password }, success);
  };
  $("#checkTeam").onclick = () => {
    const address = $("#teamAddress").value.trim();
    if (!address) return toast("输入本版 FTTeam 地址", true);
    recheck("核验并载入队伍", "check-team", { address }, "合约与主号核验通过");
  };
  $("#detach").onclick = () => {
    if (state?.team) recheck("断开本机队伍 · 不会撤销链上权限", "check-team", { address: "" }, "已断开");
  };
  $("#stop").onclick = async () => {
    try {
      await api("stop", {});
      toast("已请求停止，链上已经广播的交易无法撤回");
      poll();
    } catch (e) {
      toast(e.message, true);
    }
  };
  $$("[data-refresh]").forEach(
    (b) =>
      (b.onclick = () =>
        (!state?.locked || confirm("刷新会把本库地址发送给 RPC 节点，继续？")) &&
        act("refresh", {}, "正在刷新余额、师父及委托状态")),
  );
  $("#topUp").onchange = estimate;
  $("#autoGas").onchange = estimate;
  $("#autoClaim").onchange = () => {
    if (!$("#autoClaim").checked) $("#autoSweep").checked = false;
  };
  $("#autoSweep").onchange = () => {
    if ($("#autoSweep").checked) $("#autoClaim").checked = true;
  };
  $("#inspect").onclick = () => {
    $("#rewards").open = true;
    $("#rewards").scrollIntoView({ block: "center" });
  };
  function edit(d) {
    const s = rows[+d.row],
      address = s.address,
      who = s.label + " · " + small(address);
    let label = "";
    if (d.edit === "rename") {
      label = prompt("输入新名称", s.label)?.trim();
      if (!label) return;
    }
    if (
      d.edit === "master" &&
      !confirm(`确认改设 ${who} 为主号？它将成为补币来源、默认师父和归集地址。请先撤销旧队伍委托。`)
    )
      return;
    if (
      d.edit === "remove" &&
      (!confirm(`确认已备份 ${who} 的密钥？删除本地账号不撤销委托，不能撤回链上交易。`) ||
        prompt("输入“删除”确认移除 " + who) !== "删除")
    )
      return;
    if (d.edit === "rename") return act("seat/rename", { address, label }, "名称已更新");
    recheck(
      d.edit === "remove" ? "移除本地账号" : "设为补款与归集主号",
      "seat/" + d.edit,
      { address },
      "账号设置已更新",
    );
  }
  async function preview(d) {
    if (!state || waiting || state.job) return;
    const action = d.action,
      one = "one" in d,
      team = action === "teamPlay",
      playing = team || action === "play" || action === "rotate",
      strict = team || (playing && $("#mode").value === "together"),
      masterOnly = action === "clearTeam" || action === "deploy";
    const list = one ? [rows[+d.one]] : rows.filter((s) => sets[tab]?.has(s.address));
    if (!list.length && !masterOnly) return toast("请先勾选账号", true);
    const recovery = "recover" in d ? $("#recoveryAddress").value.trim() : "";
    if ("recover" in d && !/^0x[0-9a-fA-F]{40}$/.test(recovery)) return toast("核对并输入原队伍的完整地址", true);
    const req = {
      action,
      recovery,
      addrs: masterOnly ? [] : list.map((s) => s.address),
      rounds: one || team ? 1 : action === "rotate" ? +$("#goal").value : rounds,
      size: strict ? 24 : +$("#size").value,
      mode: strict ? "together" : "flexible",
      autoClaim: playing && !strict && $("#autoClaim").checked,
      autoSweep: playing && !strict && !one && $("#autoSweep").checked,
      topUp: playing && $("#topUp").checked,
      autoGas: playing && !strict && $("#autoGas").checked,
      amount: $("#amount").value.trim(),
      ft: +$("#ftTarget").value,
      gas: +$("#gasTarget").value,
      sectStart: +$("#sect").value,
      sweepFT: ["both", "ft"].includes(d.asset),
      sweepGas: ["both", "gas"].includes(d.asset),
    };
    waiting = true;
    buttons();
    try {
      plan = await api("preview", req);
      const p = plan;
      $("#title").textContent = (p.ticket ? "确认 · " : "只读预览 · ") + p.title;
      const lines = p.addrs.map((a, i) => `${a} ${p.fee ? " × " + p.counts[i] + " 场" : ""}`);
      $("#summary").innerHTML =
        `<strong>${p.addrs.length} 个账号${p.fee ? " · 最多 " + p.total + " 场 · 累计上限 " + f(p.fee, 0) + " FT（非预存）" : ""}</strong><p>主号：${esc(p.master)}</p>${p.team ? "<p>队伍：" + esc(p.team) + "</p>" : ""}<ul>${(p.notes || []).map((n) => `<li>${esc(n)}</li>`).join("")}</ul><details open><summary>执行地址 · ${p.addrs.length}</summary><pre>${esc(lines.join("\n"))}</pre></details>${p.skips?.length ? `<details><summary>将跳过 ${p.skips.length} 个账号</summary><pre>${esc(p.skips.join("\n"))}</pre></details>` : ""}<p class="${p.ticket ? "warn" : "mint"}">${p.ticket ? "真实链上交易，Gas 另计。仅 60 秒内有效。停止不能撤回已广播交易。" : "仅供预览，未签名。只读或暂停的功能无法执行。"}</p>`;
      $("#authorizationPassword").value = "";
      $("#authBox").hidden = !p.ticket;
      $("#execute").hidden = !p.ticket;
      $("#cancel").textContent = p.ticket ? "取消" : "关闭";
      $("#confirmBox").showModal();
      $("#cancel").focus();
    } catch (e) {
      toast(e.message, true);
    } finally {
      waiting = false;
      buttons();
    }
  }
  $("#cancel").onclick = () => $("#confirmBox").close();
  $("#confirmBox").onclose = () => {
    $("#authorizationPassword").value = "";
    $("#summary").textContent = "";
    const ticket = plan?.ticket;
    plan = null;
    buttons();
    if (ticket) api("dismiss", { ticket }).catch(() => toast("未能撤销预览，确认单将在 60 秒内过期", true));
  };
  $("#execute").onclick = async () => {
    if (!plan?.ticket || waiting || state?.locked) return;
    const ticket = plan.ticket,
      password = $("#authorizationPassword").value;
    if (!password) return $("#authorizationPassword").focus();
    $("#authorizationPassword").value = "";
    plan = null;
    $("#confirmBox").close();
    await act("execute", { ticket, password }, "已提交本地任务，请查看执行日志");
  };
  document.addEventListener("click", async (ev) => {
    const b = ev.target.closest("button");
    if (!b || b.disabled) return;
    const d = b.dataset;
    if (d.action) return preview(d);
    if (d.edit) return edit(d);
    if (d.copy) {
      try {
        await navigator.clipboard.writeText(d.copy);
        toast("地址已复制");
      } catch {
        toast("复制失败，请手动复制", true);
      }
    }
  });
  buttons();
  (async () => {
    try {
      if (!token) throw Error("请用本机刚启动时的入口，勿重复打开或刷新。关闭页面不会停止任务。");
      await api("session", {});
      await poll();
      setInterval(() => {
        if (token) poll();
      }, 2500);
    } catch (e) {
      token = "";
      $("#securityMode").textContent = e.message;
    }
  })();
})();
