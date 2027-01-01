const $ = (id) => document.getElementById(id);
let query = "",
  page = "tasks",
  rootsDraft,
  data,
  last = "",
  timer,
  working = false;
const labels = {
  running: "执行中",
  queued: "已登记",
  preparing: "准备工作区",
  dispatching: "派发中",
  steered: "已合并到同轮补充",
  waiting: "等待输入或审批",
  completed: "已结束",
  review: "待核对",
  failed: "失败",
  uncertain: "回执待核对",
  cancelled: "已取消",
  interrupted: "中断",
  pending: "等待发送",
  sending: "发送中",
  blocked: "发送受阻",
  accepted: "已受理",
  unknown: "投递未知",
  retry: "延后重试",
  withdrawn: "已撤销",
  enabled: "已启用",
  moved:"启动项路径变化，请先停用旧配置",
  inactive:"登录项未载入，请核对系统设置",
  disabled: "仅本次运行",
  approval: "等待系统批准",
  unavailable: "登录项未注册",
};
const esc = (s) =>
  String(s ?? "").replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ],
  );
const btn = (a, label, v = "", cls = "") =>
  '<button class="' +
  cls +
  '" data-action="' +
  a +
  '" data-value="' +
  esc(v) +
  '">' +
  esc(label) +
  "</button>";
const row = (title, desc, action = "") =>
  '<div class="row"><div><strong>' +
  esc(title) +
  "</strong><p>" +
  esc(desc) +
  "</p></div>" +
  action +
  "</div>";
const tag = (s) => '<span class="pill">' + esc(labels[s] || s) + "</span>";
const group = (s) => "<section>" + s + "</section>";
const date = (n) => (n ? new Date(n * 1000).toLocaleString("zh-CN") : "未知");
const intro = (title, desc) => "<h1>" + title + "</h1><p>" + esc(desc) + "</p>";
// 提示只显示本机经过裁剪的状态。
function toast(s) {
  $("toast").textContent = s;
  clearTimeout(timer);
  timer = setTimeout(() => ($("toast").textContent = ""), 5000);
}
// 设置页展示实际下载和核验结果，明确区分检查与安装。
function updatePanel(u, blocked) {
  const labels = {
    idle: "等待检查", source: "本地开发版，不检查更新", latest: "已是最新版本",
    checking: "正在检查…", found: "发现新版本", available: "当前位置无法替换，请从 GitHub Release 手动安装",
    downloading: "下载中 " + u.progress + "%", ready: "已下载并通过校验",
    applying: "正在安装…", installed: "已安装", error: "更新失败",
  };
  const version = u.new_version ? "  →  " + u.new_version : "";
  const when = Date.parse(u.last_checked);
  const detail = [labels[u.status], u.check_error || u.error,
    when > 0 ? "上次检查 " + new Date(when).toLocaleString("zh-CN") : "",
    u.status === "ready" ? blocked : ""].filter(Boolean).join(" · ");
  let actions = "";
  if (u.status === "ready") {
    actions = (blocked ? '<button disabled>安装并重启</button>' : btn("update", "安装并重启", "install", "primary")) +
      (u.dismissed ? "" : btn("update", "稍后提醒", "later"));
  } else if (!["checking","applying","downloading","source"].includes(u.status)) {
    actions = btn("update", "检查更新", "check");
  }
  return "<h2>软件更新</h2>" + group(
    row("Grok T3 Bridge " + u.current_version + version, detail,
      '<div class="actions">' + actions + "</div>") +
    row("自动更新", "启动时和每 6 小时检查 GitHub Release，自动下载并校验，确认后安装。私有仓库需要 GitHub CLI 已登录。")
  );
}
// 连接与事件订阅分别显示，断流时保留当前的派单状态。
function connectionStatus(s) {
  const remaining = s.Expires - Date.now() / 1000;
  if (s.Expires > 0 && remaining <= 0) {
    return { label: "授权已到期", detail: "请重新授权 T3，随后核对在途任务。", alert: true };
  }
  if (!s.Connected) {
    return {
      label: s.Expires > 0 ? "T3 暂不可用" : "等待 T3 授权",
      detail: s.Issue || "请在 T3 登录，然后在连接与设置中授权 Bridge。",
      alert: true,
    };
  }
  if (s.Streams !== 3) {
    return {
      label: "T3 已连接 · 轮询中",
      detail: "事件流未全部连接，Bridge 改为轮询任务状态，通知可能延迟。",
      alert: true,
      available: true,
    };
  }
  if (s.Expires > 0 && remaining <= 86400) {
    return { label: "授权即将到期", detail: "T3 授权将在 24 小时内到期，可提前重新授权。", alert: true, available: true };
  }
  return { label: "T3 已连接", detail: "事件监听正常。", alert: false, available: true };
}

// 根目录由任务引擎填充默认值，编辑期间保留当前输入。
function rootSettings(c) {
  const roots = rootsDraft || c;
  return '<div class="row"><div class="roots"><div class="root-fields">' +
    '<label for="codeRoot">仓库来源目录</label><input id="codeRoot" value="' + esc(roots.CodeRoot) + '">' +
    '<label for="workRoot">需求工作区根目录</label><input id="workRoot" value="' + esc(roots.WorkRoot) + '">' +
    '</div><p>填写本机绝对路径，留空恢复默认目录。</p><div class="actions">' +
    btn("roots", "保存根目录") + "</div></div></div>";
}

// 设置页提供 T3 授权、目录和通知配置，各项可以独立操作。
function setup(s, c, connection) {
  const noticePaused = c.Quiet || c.QueryOnly;
  return (
    "<h1>连接与设置</h1><h2>T3 与工作区</h2>" +
    group(
      row(connection.label, data.message || connection.detail,
        data.checking ? '<button disabled>等待授权…</button>' :
          btn("authorize", s.Connected || s.Expires > 0 ? "重新授权" : "连接 T3", "", "primary")) +
      row("项目管理授权",
        "请先在 T3 登录。在 T3 授权页面为 Bridge 选择 Full access（完全访问），以便创建和管理项目。") +
      row("授权到期", date(s.Expires)) +
      rootSettings(c)
    ) +
    "<h2>Grok 本机连接器</h2>" +
    group(
      '<div class="row"><div><p>在 Grok Bot 的「连接应用」添加自定义连接器，选择「命令 → 这台电脑」。粘贴下方路径，' +
      (data.windows ? "参数填写 --mcp。" : "参数留空。") +
      '</p><code>' + esc(data.command) + '</code><div class="actions">' +
      btn("copy", "复制命令") + "</div></div></div>" +
      '<div class="row"><div><strong>个人 Bot</strong><p>把描述和正文分别填入「T3 任务协作」。角色和记忆可按需合并，tutu-stack.md 单独作为参考资料。</p><div class="actions">' +
      btn("copy", "复制角色", "chief") + btn("copy", "复制记忆模板", "memory") +
      btn("copy", "复制 Skill 描述", "description") + btn("copy", "复制 Skill", "skill") +
      btn("copy", "复制参考资料", "tutu-stack") +
      "</div></div></div>"
    ) +
    "<h2>结果通知</h2>" +
    group(
      '<div class="row"><div><strong>' + (c.Route ? "通知路由已验证" : "通知路由未配置") +
      '</strong><p>请个人 Bot 创建 Webhook 例程或更新原指令。首次配置时复制地址和密钥，收到试发消息后输入校验码。</p><div class="actions">' +
      btn("copy", "复制例程指令", "routine") +
      btn("route", c.Route ? "更换并验证" : "配置并试发") +
      '<input id="verify" aria-label="聊天校验码" placeholder="聊天校验码" size="10" maxlength="8">' +
      btn("verify", "验证") + "</div></div></div>" +
      row("暂停通知", c.QueryOnly ? "通知已停用，可在这里恢复。" : "暂停期间保留待发通知。",
        btn("quiet", noticePaused ? "恢复通知" : "暂停通知")) +
      row("通知内容", c.Summary ? "发送 T3 最终回复、问题原文与标识、会话链接到个人 Grok 云端" : "仅发送状态",
        btn("summary", c.Summary ? "仅发送状态" : "发送完整回复"))
    ) +
    updatePanel(data.update, data.updateBlocked)
  );
}
// 任务和通知分别渲染，避免把 HTTP 受理显示成消息已读。
function render() {
  const expanded = new Set(
    [...document.querySelectorAll("details[open]")].map((el) => el.id),
  );
  const s = data.state,
    c = s.Config,
    jobs = (s.Jobs || []).slice().reverse(),
    notices = (s.Notices || []).slice().reverse();
  const connection = connectionStatus(s);
  document
    .querySelectorAll("[data-page]")
    .forEach((b) => (b.className = b.dataset.page === page ? "selected" : ""));
  $("health").innerHTML =
    '<strong style="margin:0;font-size:13px">' +
    esc(connection.label) +
    "</strong><small>Bridge " + esc(data.update.current_version) +
    (data.update.new_version && !data.update.dismissed ? " · 有新版本" : " · 本机") + "</small>";
  let html = "";
  if (page === "setup") html = setup(s, c, connection);
  if (page === "tasks") html = taskRows(jobs, c, expanded, connection, s.Following, s.Hints);
  if (page === "delivery") html = deliveryRows(notices);
  if (page === "diagnose") html = diagnostics(s, c, connection);
  $("main").innerHTML = html;
  filterTasks();
}
// 需求使用固定根目录归组，旧项目按 T3 环境和项目标识归组。
function taskGroups(jobs) {
  const groups = new Map();
  const recent = [...jobs].sort((a, b) => b.Updated - a.Updated || b.Created - a.Created);
  for (const job of recent) {
    const w = job.Workspace || {};
    const project = w.ProjectID || job.Project;
    let key = "scratch";
    if (w.Root) key = "root:" + w.Root;
    else if (project) key = JSON.stringify([job.Binding.EnvironmentID || "", project]);
    else if (w.Name) key = "pending:" + w.Name;
    let g = groups.get(key);
    if (!g) {
      const fallback = project ? "已有项目 " + project : w.Root || "Scratch";
      g = { name: "", fallback, root: "", branch: "", pending: 0, jobs: [] };
      groups.set(key, g);
    }
    g.name ||= w.Name;
    g.root ||= w.Root || (project ? job.Root : "");
    g.branch ||= w.Branch || job.Binding.Branch || "";
    g.pending += needsAttention(job.State) ? 1 : 0;
    g.jobs.push(job);
  }
  return groups.values();
}

// 等待用户处理和回执核对都计入需求的待处理任务。
function needsAttention(state) {
  return ["waiting", "review", "uncertain"].includes(state);
}

// 任务行和提示来自同一次桌面状态读取。原会话执行情况和通知送达分开显示。
function taskInfo(j, hint) {
  const source = { bridge: "Bridge 登记", observed: "关注续轮", manual: "手动跟踪" };
  const attention = { history_gap: "历史不完整，请回查原会话", no_result_text: "无最终文本，请核对产物", needs_check: "跟踪需核对" };
  const delivery = ["blocked", "unknown"].includes(hint.Notification) ? labels[hint.Notification] : "";
  return [source[j.Source], ...(hint.Attention || []).map((key) => attention[key]), delivery].filter(Boolean).join(" · ");
}

// 每条任务显示本轮状态和实际模型，原会话入口无需展开详情。
function taskRow(j, g, expanded, followed, hint = {}) {
  const b = j.Binding;
  const model = b.ModelSelection?.model ? b.ModelSelection : j.Model;
  const state = labels[j.State] || j.State;
  const info = taskInfo(j, hint);
  const filter = [j.Title, j.Ref, state, info, g.name || g.fallback, g.root, g.branch, model?.model].join(" ").toLowerCase();
  return '<div class="row task-row" data-filter="' + esc(filter) + '">' +
    '<details id="' + esc(j.Key) + '" ' + (expanded.has(j.Key) ? "open" : "") + ">" +
    "<summary>" + esc(j.Title || j.Ref) + "　" + tag(j.State) + '<span class="task-meta">' +
    esc([j.Ref + " · 第 " + j.Revision + " 轮", model?.model || "模型由 T3 选择", date(j.Updated), info].filter(Boolean).join(" · ")) +
    "</span></summary><p>" + esc(j.Error || j.Summary || "完整内容请在 T3 查看") +
    "</p><code>" + esc(b.ThreadID) + "<br>" + esc(b.RunID) + "</code></details>" +
    '<div class="task-actions">' +
    (b.ThreadID && (b.Link || b.EnvironmentID) ? btn("open", "打开原会话", j.Key) : "") +
    (followed ? btn("unwatch", "取消关注", j.Ref) : "") +
    (needsAttention(j.State) || j.State === "running" ? btn("recheck", "重新核对", j.Key) : "") +
    "</div></div>";
}

// 任务中心默认打开，授权和断流提示保留已跟踪任务的入口。
function taskRows(jobs, c, expanded, connection, following = {}, hints = {}) {
  const dispatch = c.Pause ? "新派单已暂停" : connection.available ? "可接收新派单" : "连接后可派单";
  const cards = [...taskGroups(jobs)].map((g) =>
    '<section data-task-group><header class="task-group"><div><h2>' + esc(g.name || g.fallback) + "</h2>" +
    (g.root ? "<p>" + esc([g.root, g.branch].filter(Boolean).join(" · ")) + "</p>" : "") +
    '</div>' + (g.pending ? tag("待处理 " + g.pending) : "") + "</header>" +
    g.jobs.map((j) => taskRow(j, g, expanded, following[j.Key], hints[j.Key])).join("") + "</section>",
  ).join("");
  return (
    "<h1>任务中心</h1>" +
    (connection.alert ? group(row(connection.label, connection.detail, '<button data-page="setup">连接与设置</button>')) : "") +
    '<div class="actions">' +
    '<input id="search" aria-label="搜索任务" placeholder="搜索标题、引用、状态或需求" value="' +
    esc(query) + '">' + btn("pause", c.Pause ? "恢复新派单" : "暂停新派单") +
    tag(dispatch) + "</div>" +
    (cards ? cards + '<p id="noTasks" hidden>没有符合条件的任务</p>' :
      group('<div class="blank"><strong>尚未收到任务</strong><p>在 Grok Bot 中说「交给 T3 帮我分析…」。</p></div>'))
  );
}
// 补发保留原投递号。
function deliveryRows(notices) {
  return (
    intro(
      "通知记录",
      "已受理仅表示 Webhook 收到请求。补发会再次唤醒例程，不会重跑任务。",
    ) +
    group(
      notices
        .map((n) =>
          row(
            n.Notice.task_ref +
              " · 第 " +
              n.Notice.revision +
              " 轮　" +
              (labels[n.State] || n.State),
            "尝试 " +
              n.Attempts +
              " 次　" +
              (n.Notice.summary || labels[n.Notice.kind] || ""),
            '<div class="actions">' +
              (["unknown", "accepted", "blocked"].includes(n.State)
                ? btn("replay", "补发", n.Notice.delivery_id)
                : "") +
              (!["accepted", "sending", "withdrawn"].includes(n.State)
                ? btn("withdraw", "仅本机保留", n.Notice.delivery_id)
                : "") +
              "</div>",
          ),
        )
        .join("") || row("暂无通知", "验证消息不计入任务通知。"),
    )
  );
}
// 诊断只暴露最近心跳与授权到期时间。
function diagnostics(s, c, connection) {
  return (
    intro("运行诊断", "只显示连接信息，不显示密钥。") +
    group(
      row("T3 事件流", s.Issue || connection.detail, tag(s.Streams + " / 3")) +
        row("授权到期", date(s.Expires)) +
        row("连接器", data.command) +
        row("最近本机调用", date(s.LastCall)) +
        row("登录时启动", labels[data.login] || "尚未配置",
          ["enabled", "moved", "inactive"].includes(data.login)
            ? btn("login", "关闭自启", "disable")
            : btn("login", "启用自启", "enable")) +
        Object.entries(s.Beats || {})
          .map(([k, v]) => row(k, date(v)))
          .join("") +
        row("通知路由", c.Route ? "已验证" : "尚未验证") +
        row(
          "本机存储",
          "已结束任务 7 天后清除正文。临时任务 30 天后清除映射，项目绑定和待处理任务保留。",
          btn("clean", "清理已结束记录"),
        ),
    ) +
    group(
      row(
        "停用指引",
        "先暂停派单，核对任务和积压。在 Grok 暂停例程、移除连接器和 Skill，在 T3 撤销授权。在运行诊断关闭登录自启，再退出应用。",
        btn("forget", "清除本机授权"),
      ),
    )
  );
}
// 窗口只通过内嵌资源处理器操作后台。
async function call(Action = "status", Value = "", roots) {
  if (working) return;
  working = true;
  try {
    const r = await fetch("/api", {
      method: "POST",
      headers: { "X-Bridge": "local", "Content-Type": "application/json" },
      body: JSON.stringify({ Action, Value, ...roots }),
    });
    const raw = await r.text();
    if (!r.ok) throw Error(raw);
    if (Action === "roots") rootsDraft = undefined;
    if (raw !== last || Action !== "status") {
      data = JSON.parse(raw);
      last = raw;
      render();
    }
    if (Action === "roots") toast("已保存根目录");
    if (Action === "copy") toast("已复制到剪贴板");
    if (Action === "route") toast("已提交测试消息，请在目标聊天核对");
  } catch (e) {
    toast(e.message);
  } finally {
    working = false;
  }
}
document.addEventListener("click", (ev) => {
  const b = ev.target.closest("button");
  if (!b) return;
  if (b.dataset.page && data) {
    page = b.dataset.page;
    render();
    scrollTo(0, 0);
    return;
  }
  const a = b.dataset.action;
  let v = b.dataset.value;
  if (a === "verify") {
    v = $("verify").value.trim();
    if (!v) return;
  }
  if (a === "roots") {
    call(a, "", { CodeRoot: $("codeRoot").value, WorkRoot: $("workRoot").value });
    return;
  }
  if (a) call(a, v);
});
// 搜索只过滤本地任务，并隐藏没有匹配任务的需求组。
function filterTasks() {
  const term = query.trim().toLowerCase();
  let anyMatch = false;
  for (const group of document.querySelectorAll("[data-task-group]")) {
    let groupMatch = false;
    for (const row of group.querySelectorAll("[data-filter]")) {
      row.hidden = !row.dataset.filter.includes(term);
      groupMatch ||= !row.hidden;
    }
    group.hidden = !groupMatch;
    anyMatch ||= groupMatch;
  }
  if ($("noTasks")) $("noTasks").hidden = anyMatch;
}
document.addEventListener("input", (ev) => {
  if (ev.target.id === "search") {
    query = ev.target.value;
    filterTasks();
  }
  if (["codeRoot", "workRoot"].includes(ev.target.id)) {
    rootsDraft = { CodeRoot: $("codeRoot").value, WorkRoot: $("workRoot").value };
  }
});
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) call();
});
call();
setInterval(() => {
  if (
    !document.hidden &&
    !["INPUT", "SELECT"].includes(document.activeElement?.tagName)
  )
    call();
}, 2500);
