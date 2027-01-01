// 通过管理窗口的事件验证路由、状态展示和配置请求。
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { test } from "node:test";
import assert from "node:assert/strict";

const script = readFileSync(new URL("./ui.js", import.meta.url), "utf8");

// 窗口 API 的响应由调用者提供，使用与生产相同的页面和按钮事件。
async function loadWindow(state, reply = () => {}) {
  const elements = { main: {}, health: {}, toast: {}, codeRoot: {}, workRoot: {} };
  const handlers = {};
  const calls = [];
  const data = { state, update: { current_version: "0.1.0", status: "source" } };
  const ui = {
    document: {
      addEventListener: (event, fn) => { handlers[event] = fn; },
      getElementById: (id) => elements[id],
      querySelectorAll: () => [],
    },
    fetch: async (_, { body }) => {
      const request = JSON.parse(body);
      calls.push(request);
      reply(request, data);
      return { ok: true, text: async () => JSON.stringify(data) };
    },
    scrollTo() {},
    setInterval() {},
    setTimeout() {},
    clearTimeout() {},
  };
  runInNewContext(script, ui);
  await new Promise(setImmediate);
  return {
    elements,
    calls,
    ui,
    async click(dataset) {
      handlers.click({ target: { closest: () => ({ dataset }) } });
      await new Promise(setImmediate);
    },
  };
}

test("首次运行进入任务中心，授权和通知配置独立于接单偏好", async () => {
  const { elements, click } = await loadWindow({
    Connected: false, Streams: 0, Expires: 0,
    Config: { CodeRoot: "/code", WorkRoot: "/work" },
  });
  assert.match(elements.main.innerHTML, /任务中心.*等待 T3 授权.*暂停新派单/);
  await click({ page: "setup" });
  assert.match(elements.main.innerHTML, /请先在 T3 登录.*Full access.*授权到期/);
  assert.match(elements.main.innerHTML, /id="codeRoot" value="\/code".*id="workRoot" value="\/work"/);
  assert.doesNotMatch(elements.main.innerHTML, /默认模型|确认一致|启用派单|personal|仅查询模式/);
  assert.match(elements.main.innerHTML, /通知路由未配置.*暂停通知.*仅发送状态/);
});

test("断流降级、授权即将到期和授权过期各有对应提示", async () => {
  const now = Math.floor(Date.now() / 1000);
  const state = { Connected: true, Streams: 1, Expires: now + 172800, Config: {} };
  const { elements, ui } = await loadWindow(state);
  assert.match(elements.main.innerHTML, /轮询任务状态.*可接收新派单/);
  Object.assign(state, { Expires: now + 3600, Streams: 3 });
  await ui.call();
  assert.match(elements.main.innerHTML, /授权即将到期/);
  state.Expires = now - 3600;
  await ui.call();
  assert.match(elements.main.innerHTML, /授权已到期.*重新授权 T3/);
});

test("同一需求的会话归组，Scratch 和同名项目保留各自入口", async () => {
  // 为需求中的各会话构造后端状态记录，包含暂无会话的准备任务。
  const workspace = { Name: "导出订单", Root: "/work/orders", ProjectID: "project", Branch: "feat/orders" };
  const binding = { EnvironmentID: "local", ThreadID: "thread", ModelSelection: { model: "actual-model" } };
  const job = (Key, Title, State, Updated, Workspace, Binding) =>
    ({ Key, Ref: Key, Title, State, Updated, Workspace, Binding, Revision: 1, Model: { model: "requested-model" } });
  const { elements, calls, click } = await loadWindow({
    Connected: true, Streams: 3, Config: {},
    Following: { dev: true },
    Jobs: [
      job("scratch", "查文档", "completed", 1, {}, {}),
      job("plan", "方案", "completed", 2, workspace, binding),
      job("dev", "开发", "waiting", 3, workspace, { ...binding, ThreadID: "dev" }),
      job("verify", "验收", "preparing", 4, workspace, {}),
      job("steer", "补充要求", "steered", 3, workspace, { ...binding, ThreadID: "dev" }),
      job("other", "另一项需求", "running", 1, { ...workspace, ProjectID: "other", Root: "/work/other" }, binding),
    ],
  });
  const html = elements.main.innerHTML;
  assert.equal((html.match(/<h2>导出订单<\/h2>/g) || []).length, 2);
  assert.match(html, /\/work\/orders · feat\/orders.*待处理 1.*验收.*准备工作区.*开发.*等待输入或审批.*方案/);
  assert.match(html, /Scratch.*查文档/);
  assert.match(html, /actual-model/);
  assert.match(html, /data-action="open" data-value="dev">打开原会话/);
  assert.match(html, /补充要求.*已合并到同轮补充.*data-action="open" data-value="steer">打开原会话/);
  assert.doesNotMatch(html, /data-action="open" data-value="verify"/);
  assert.match(html, /data-action="unwatch" data-value="dev">取消关注/);
  assert.equal((html.match(/取消关注/g) || []).length, 1);
  await click({ action: "open", value: "dev" });
  assert.deepEqual(calls.at(-1), { Action: "open", Value: "dev" });
});

test("设置一次发送并读回两个根目录，暂停新派单可恢复", async () => {
  const { elements, calls, click } = await loadWindow({ Connected: true, Streams: 3, Config: {} }, (request, { state }) => {
    if (request.Action === "roots") {
      state.Config.CodeRoot = request.CodeRoot;
      state.Config.WorkRoot = request.WorkRoot;
    }
    if (request.Action === "pause") state.Config.Pause = !state.Config.Pause;
  });
  await click({ action: "pause" });
  assert.match(elements.main.innerHTML, /恢复新派单.*新派单已暂停/);
  await click({ action: "pause" });
  assert.match(elements.main.innerHTML, /暂停新派单.*可接收新派单/);
  await click({ page: "setup" });
  elements.codeRoot.value = "/new/repositories";
  elements.workRoot.value = "/new/worktrees";
  await click({ action: "roots" });
  assert.deepEqual(calls.at(-1), {
    Action: "roots", Value: "", CodeRoot: "/new/repositories", WorkRoot: "/new/worktrees",
  });
  assert.match(elements.main.innerHTML, /id="codeRoot" value="\/new\/repositories".*id="workRoot" value="\/new\/worktrees"/);
});

test("仅已校验的更新提供安装动作", async () => {
  let status = "idle";
  let blocked = "";
  const { elements, click, ui } = await loadWindow({ Config: {} }, (_, data) => {
    data.update.status = status;
    data.updateBlocked = blocked;
  });
  await click({ page: "setup" });
  for (const next of ["idle", "checking", "downloading", "latest", "error", "ready"]) {
    status = next;
    await ui.call();
    assert.equal(elements.main.innerHTML.includes("安装并重启"), status === "ready");
  }
  blocked = "有任务正在准备工作区，请稍后安装";
  await ui.call();
  assert.match(elements.main.innerHTML, /准备工作区.*<button disabled>安装并重启<\/button>/);
  assert.doesNotMatch(elements.main.innerHTML, /data-value="install"/);
});

// 分别复制角色、技能描述、正文、记忆、资料和回调规则，避免覆盖不同的 Grok 字段。
test("设置中的协作模板分别复制，说明完整通知会发送问题原文", async () => {
  const { elements, calls, click } = await loadWindow({ Config: { Summary: true } });
  await click({ page: "setup" });
  const view = elements.main.innerHTML;
  assert.match(view, /问题原文/);
  for (const value of ["chief", "description", "skill", "memory", "tutu-stack", "routine"]) {
    assert.ok(view.includes(`data-action="copy" data-value="${value}"`), value);
    await click({ action: "copy", value });
    assert.deepEqual(calls.at(-1), { Action: "copy", Value: value });
  }
});

// 任务行应同时显示跟踪与投递问题，缺少提示的旧记录仍会渲染。
test("任务中心区分核对、历史缺口、正文缺失和通知异常", async () => {
  const { elements } = await loadWindow({
    Config: {}, Jobs: [
      { Key: "a", Ref: "one", State: "review", Source: "manual", Binding: {} },
      { Key: "b", Ref: "two", State: "completed", Source: "observed", Binding: {} },
      { Key: "c", Ref: "old", State: "completed", Binding: {} },
    ],
    Hints: {
      a: { Attention: ["needs_check"], Notification: "unknown" },
      b: { Attention: ["history_gap", "no_result_text"], Notification: "blocked" },
    },
  });
  assert.match(elements.main.innerHTML, /手动跟踪 · 跟踪需核对 · 投递未知/);
  assert.match(elements.main.innerHTML, /关注续轮 · 历史不完整，请回查原会话 · 无最终文本，请核对产物 · 发送受阻/);
  assert.match(elements.main.innerHTML, /old/);
});
