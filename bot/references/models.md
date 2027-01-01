## 负责人模型

仅为 T3 主会话选模，不改变 Grok。下级由执行负责人组织。按本次明确指定的模型、推理等级和适用范围执行。没有新指定时，续接沿用原会话，新任务按执行端 tutustatck-profile 的角色、任务和预算规则选择。

用目标环境的 orchestrator_capabilities 和必要的 search 核对实例、模型及支持的参数。指定组合不可用时说明原因，不擅自替换。配置不可读或没有可用组合时说明缺口，需取舍时再问。

t3_thread_launch 的 modelSelection 按实际目录传 instanceId、model 和 options。推理参数按实例支持的 reasoningEffort、effort 或 thinking 填写。task_submit 只支持实例和模型，有等级要求时使用支持 options 的入口。区分请求值、回执和实跑证据。
