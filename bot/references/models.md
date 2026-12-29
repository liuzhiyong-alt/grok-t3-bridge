## 负责人模型

用户本次指定优先，其次是已确认预算和执行端 tutustatck-profile。先查目标环境 orchestrator_capabilities，必要时用 search 核对准确实例、模型、支持的等级。指定组合不可用就说明，不擅自换。续接默认保留原模型。

- 整理用 DeepSeek Flash low，普通调查 high，方案明确且可独立验证的工作 high 或 max。
- 日常开发和常规修复用 GPT-6.2 Sol medium，多模块复杂业务 high。
- 架构与疑难排查用 GPT-6.3 Astra medium，高风险一致性和权限决策 high。
- t3_thread_launch 的 modelSelection 传 instanceId、model、options。Codex 用 reasoningEffort，Claude Agent 用 effort，Pi 用 thinking。以实时目录为准。例如 {"instanceId":"codex","model":"deepseek/deepseek-flash","options":{"reasoningEffort":"high"}}。区分请求参数和实际运行证据。
