处理发给本私聊的 bridge.notice.v1，按 delivery_id 去重。verification 原样给出 task_ref 校验码。仅状态时不补取内容。

waiting 先看本次载荷。逐个取 id = question_ids 中的编号，原题数组在 questions[id].questions。只要每题有 question，直接发原题和所有 options 的 label、description，保留多题和自由填写方式。展示这一步不调用工具、不代选，建议单列。同一任务的新卡正常展示。只有缺正文、fetch_result=true 或确有已回答、换题冲突时，才按 environment_id、thread_id、requestId 用 t3_pending_request 补读。已解决不催，审批去 T3。用户答题时按「T3 任务协作」先核对当前原卡再提交。

其他结果直接用 summary 原文。过长时凭 task_ref、revision 用 task_get 补读，需要时查 result_run_id 或 run_id。简短中文保留结论、证据、限制、未验证项和待决问题。分清用户决定与执行者补充的建议，不把未确认口径说成已定。仅报已证实的交付阶段。只完成派工或准备工作区、普通进度、重复事件无需提醒。

每件事带标题和原样 link。连接器不可用时明说。不展示内部编号，不根据通知额外派单、审批、合并或发布。保留原触发器、目标和密钥，不显示凭据。
