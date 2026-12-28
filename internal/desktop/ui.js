const $ = (id) => document.getElementById(id);
let query = "",
  page = "",
  data,
  last = "",
  timer,
  working = false;
const labels = {
  running: "执行中",
  queued: "已登记",
  dispatching: "派发中",
  waiting: "等你处理",
  completed: "已结束",
  review: "待核对",
  failed: "失败",
  uncertain: "正在核对",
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
// 将随机码与操作分开，避免把校验码误认作按钮名称。
function connectionProof(code, verified) {
  if (!code) return "";
  const same = code === verified;
  return '<div class="proof"><div><span>连接校验码</span> <code>' +
    esc(code) + "</code><p>" +
    (same ? "已与 Grok 核对。再次调用 bridge_ping 可生成新码。" :
      "请与 Grok 私聊中的校验码核对。两边相同才确认。") +
    "</p></div>" + (same ? tag("已确认") : btn("confirm", "确认一致", code)) + "</div>";
}
// 设置页展示实际下载和核验结果，明确区分检查与安装。
function updatePanel(u) {
  const labels = {
    idle: "等待检查", source: "本地开发版，不检查更新", latest: "已是最新版本",
    checking: "正在检查…", found: "发现新版本", available: "当前位置无法替换，请从 GitHub Release 手动安装",
    downloading: "下载中 " + u.progress + "%", ready: "已下载并通过校验",
    applying: "正在安装…", installed: "已安装", error: "更新失败",
  };
  const version = u.new_version ? "  →  " + u.new_version : "";
  const when = Date.parse(u.last_checked);
  const detail = [labels[u.status], u.check_error || u.error,
    when > 0 ? "上次检查 " + new Date(when).toLocaleString("zh-CN") : ""].filter(Boolean).join(" · ");
  let actions = "";
  if (u.status === "ready") {
    actions = btn("update", "安装并重启", "install", "primary") +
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
// 连接向导按真实状态呈现可恢复的步骤。
function setup(s, c) {
  const models = (s.Models || [])
    .map(
      (m, i) =>
        '<option value="' +
        i +
        '" ' +
        (m.model === c.Model.model && m.instanceId === c.Model.instanceId
          ? "selected"
          : "") +
        ">" +
        esc(m.instanceId + "  /  " + m.model) +
        "</option>",
    )
    .join("");
  return (
    intro(
      "连接与设置",
      "按顺序完成首次连接。授权和通知密钥由本机系统加密保管。",
    ) +
    group(
      row(
        "01　登录时启动",
        labels[data.login] || "尚未配置",
        btn(
              "login",
              ["enabled","moved","inactive"].includes(data.login) ? "关闭自启" : "启用自启",
              ["enabled","moved","inactive"].includes(data.login) ? "disable" : "enable",
            ),
      ) +
        row(
          "02　授权 T3 Code",
          data.message ||
            s.Issue ||
            (s.Streams !== 3
              ? "正在连接事件流"
              : c.Model.model
                ? "事件监听已连接"
                : "事件监听已连接，请选择默认模型。"),
          btn(
            "authorize",
            data.checking ? "等待授权…" : s.Models ? "重新授权" : "连接 T3",
            "",
            "primary",
          ),
        ) +
        (models
          ? '<div class="row"><div style="width:100%">默认模型<select id="model"><option value="">选择模型…</option>' +
            models +
            "</select></div></div>"
          : "") +
        '<div class="row"><div><strong>03　Grok 本机连接器</strong><p>在 Grok Bot 的「连接应用」添加自定义连接器，选择「命令 → 这台电脑」。粘贴下方路径，' + (data.windows ? "参数填写 --mcp。" : "参数留空。") + '在 Grok 私聊中调用 bridge_ping 获取连接校验码。</p><code>' +
        esc(data.command) +
        '</code><div class="actions">' +
        btn("copy", "复制命令") +
        btn("copy", "复制 Skill", "skill") +
        (c.Probe ? tag("已验证") : "") +
        "</div>" +
        connectionProof(s.Probe, c.Probe) +
        "</div></div>" +
        '<div class="row"><div><strong>04　结果通知</strong><p>将例程指令发送给个人 Bot。在例程详情复制地址和密钥，依次粘贴到安全输入框。收到测试消息后输入校验码。</p><div class="actions">' +
        btn("copy", "复制例程指令", "routine") +
        btn("route", c.Route ? "更换并验证" : "配置并试发") +
        '<input id="verify" placeholder="聊天校验码" size="10" maxlength="8">' +
        btn("verify", "验证") +
        (c.Route ? tag("已验证") : "") +
        "</div></div></div>" +
        row(
          "05　允许派单",
          c.Enabled
            ? "已启用。请保留 Grok 每次调用确认。"
            : "默认关闭，开启后可发起受监督的 Scratch 任务。",
          btn("enabled", c.Enabled ? "关闭" : "启用派单", "", "primary"),
        ),
    ) +
    "<h2>隐私与投递</h2>" +
    group(
      row(
        "仅查询模式",
        "不发送通知，新任务以后也不会补发。",
        btn("query", c.QueryOnly ? "已开启" : "已关闭"),
      ) +
        row(
          "允许简短结论",
          "仅对新 Scratch 任务发送筛选过的标题和公开摘要。",
          btn("summary", c.Summary ? "已开启" : "已关闭"),
        ) +
        row(
          "暂停通知",
          "保留待发队列，恢复后继续。",
          btn("quiet", c.Quiet ? "恢复通知" : "暂停通知"),
        ),
    ) +
    updatePanel(data.update) +
    "<h2>个人项目 · 试用</h2>" +
    group(
      '<div class="row"><div class="project"><strong>开发别名 personal</strong><p>仅允许一个由你确认的个人 Git 仓库。T3 使用独立工作树，仅外发状态。受监督模式无法保证只读，禁止接入公司项目。</p>' +
        (c.Project
          ? "<p>" +
            esc(c.Root) +
            " · " +
            esc(c.Base) +
            "</p>" +
            btn("project", "移除授权", "remove")
          : '<div class="actions"><input id="root" placeholder="已在 T3 打开的个人仓库绝对路径">' +
            btn("project", "核实并登记") +
            "</div>") +
        "</div></div>",
    )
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
  if (!page) page = c.Enabled ? "tasks" : "setup";
  document
    .querySelectorAll("[data-page]")
    .forEach((b) => (b.className = b.dataset.page === page ? "selected" : ""));
  $("health").innerHTML =
    '<strong style="margin:0;font-size:13px">' +
    (s.Streams === 3 ? "●  T3 已连接" : "○  等待连接") +
    "</strong><small>Bridge " + esc(data.update.current_version) +
    (data.update.new_version && !data.update.dismissed ? " · 有新版本" : " · 本机") + "</small>";
  let html = "";
  if (page === "setup") html = setup(s, c);
  if (page === "tasks") html = taskRows(jobs, c, expanded);
  if (page === "delivery") html = deliveryRows(notices);
  if (page === "diagnose") html = diagnostics(s, c);
  $("main").innerHTML = html;
  filterTasks();
}
// 轮次详情只渲染本机已核验的绑定。
function taskRows(jobs, c, expanded) {
  return (
    intro("任务中心", "按任务和轮次核对结果。需要审批时请在 T3 Code 中处理。") +
    '<div class="actions">' +
    '<input id="search" placeholder="搜索标题、引用、状态或项目" value="' +
    esc(query) +
    '">' +
    btn("pause", c.Pause ? "恢复新派单" : "暂停新派单") +
    tag(c.Enabled ? "已开放" : "未开放") +
    "</div>" +
    group(
      jobs
        .map(
          (j) =>
            '<div class="row" data-filter="' +
            esc(
              [
                j.Title,
                j.Ref,
                labels[j.State],
                j.Project ? "personal" : "scratch",
              ]
                .join(" ")
                .toLowerCase(),
            ) +
            '"><details id="' +
            esc(j.Key) +
            '" ' +
            (expanded.has(j.Key) ? "open" : "") +
            "><summary>" +
            esc(j.Title) +
            "　" +
            tag(j.State) +
            "　<code>" +
            esc(j.Ref) +
            " · 第 " +
            j.Revision +
            " 轮</code></summary><p>" +
            esc(j.Error || j.Summary || "完整内容请在 T3 查看") +
            "</p><code>" +
            esc(j.Binding.ThreadID) +
            "<br>" +
            esc(j.Binding.RunID) +
            "</code><p>" +
            date(j.Updated) +
            '</p><div class="actions">' +
            (j.Binding.Link ? btn("open", "打开原会话", j.Key) : "") +
            (["uncertain", "review", "running", "waiting"].includes(j.State)
              ? btn("recheck", "重新核对", j.Key)
              : "") +
            "</div></details></div>",
        )
        .join("") ||
        '<div class="blank"><strong>尚未收到任务</strong><p>连接完成后，在 Grok Bot 中说「交给 T3 帮我分析…」。</p></div>',
    )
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
function diagnostics(s, c) {
  return (
    intro("运行诊断", "只显示连接信息，不显示密钥。") +
    group(
      row("T3 事件流", s.Issue || "监听正常", tag(s.Streams + " / 3")) +
        row("授权到期", date(s.Expires)) +
        row("连接器", data.command) +
        row("最近本机调用", date(s.LastCall)) +
        Object.entries(s.Beats || {})
          .map(([k, v]) => row(k, date(v)))
          .join("") +
        row("通知路由", c.Route ? "已验证" : "尚未验证") +
        row(
          "本机存储",
          "已结束任务 7 天后去除正文，30 天后删除映射。保留待处理任务。",
          btn("clean", "清理已结束记录"),
        ),
    ) +
    group(
      row(
        "停用指引",
        "先暂停派单，核对任务和积压。在 Grok 暂停例程、移除连接器和 Skill，在 T3 撤销授权。在设置中关闭登录自启，再退出应用。",
        btn("forget", "清除本机授权"),
      ),
    )
  );
}
// 窗口只通过内嵌资源处理器操作后台。
async function call(Action = "status", Value = "", Model) {
  if (working) return;
  working = true;
  try {
    const r = await fetch("/api", {
      method: "POST",
      headers: { "X-Bridge": "local", "Content-Type": "application/json" },
      body: JSON.stringify({ Action, Value, Model }),
    });
    const raw = await r.text();
    if (!r.ok) throw Error(raw);
    if (raw !== last || Action !== "status") {
      data = JSON.parse(raw);
      last = raw;
      render();
    }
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
  if (a === "project") {
    v = v === "remove" ? "" : $("root").value.trim();
  }
  call(a, v);
});
document.addEventListener("change", (ev) => {
  if (ev.target.id === "model" && ev.target.value !== "")
    call("model", "", data.state.Models[Number(ev.target.value)]);
});
// 本机检索只过滤已有行，不发送搜索词。
function filterTasks() {
  document
    .querySelectorAll("[data-filter]")
    .forEach(
      (el) =>
        (el.hidden = !el.dataset.filter.includes(query.trim().toLowerCase())),
    );
}
document.addEventListener("input", (ev) => {
  if (ev.target.id === "search") {
    query = ev.target.value;
    filterTasks();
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
