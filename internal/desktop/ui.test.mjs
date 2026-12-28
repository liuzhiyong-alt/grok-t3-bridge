// 在无浏览器环境验证连接校验与更新状态的展示语义。
import { readFileSync } from "node:fs";
import { runInNewContext } from "node:vm";
import { test } from "node:test";
import assert from "node:assert/strict";

const ui = {};
// 仅隔离宿主事件和初始请求，加载与应用相同的渲染代码。
runInNewContext(readFileSync(new URL("./ui.js", import.meta.url), "utf8"), Object.assign(ui, {
  document: { addEventListener() {} },
  fetch: () => new Promise(() => {}),
  setInterval() {},
}));

test("连接校验码有独立说明，随机码不出现在按钮文字中", () => {
  const code = "ABC34567";
  const markup = ui.connectionProof(code, "");
  assert.match(markup, /连接校验码.*<code>ABC34567<\/code>/);
  assert.match(markup, /data-value="ABC34567">确认一致<\/button>/);
  assert.doesNotMatch(markup, /<button[^>]*>[^<]*ABC34567/);
  assert.match(ui.connectionProof(code, code), /已确认/);
  assert.equal(ui.connectionProof("", ""), "");
});

test("仅已校验的更新提供安装动作", () => {
  for (const status of ["idle", "checking", "downloading", "latest", "error", "ready"]) {
    const markup = ui.updatePanel({ current_version: "0.1.0", status });
    assert.equal(markup.includes("安装并重启"), status === "ready");
  }
});
