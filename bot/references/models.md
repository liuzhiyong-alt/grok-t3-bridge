## 负责人模型

只选主会话模型，下级由 T3 组织。用户本次指定的模型、等级和适用范围优先，其次是已确认预算和执行端 tutustatck-profile。先查目标环境 orchestrator_capabilities，必要时用 search 核对准确实例、模型、支持的等级。指定组合不可用就说明，不擅自换。续接默认保留原模型。

- 普通调查和简单目标负责人用 DeepSeek Flash high。多项约束已定且可独立验证时，个人配置明确许可且运行时支持才可用 max。
- 日常开发和常规修复用 GPT-6.2 Sol medium，多模块复杂业务 high。
- 架构与疑难排查用 GPT-6.3 Astra medium，高风险一致性和权限决策 high。
- t3_thread_launch 的 modelSelection 传 instanceId、model、options。Codex 用 reasoningEffort，Claude Agent 用 effort，Pi 用 thinking。以实时目录为准。例如 {"instanceId":"codex","model":"deepseek/deepseek-flash","options":{"reasoningEffort":"high"}}。区分请求参数和实际运行证据。
