# doc/log/ 记录索引

> 性质：**某一时刻的记录**，不是方案，也不是施工真源。
> 回答「当时为什么这么做、做到哪一步」，不回答「现在该怎么做」；与 `doc/NN` 冲突时以 `doc/NN` 为准。
> 文件名带日期。时间推移不搬家——状态只在这里或正文头注里改。

| 日期 | 文档 | 类型 | 一句话 |
|---|---|---|---|
| 2026-09-30 | [未提交改动审查交接](2026-09-30-uncommitted-review-handoff.md) | 交接 | 旧线末期未清问题（media_offload 五问等） |
| 2026-10-07 | [v6 现状与能力差距](2026-10-07-v6-gap-handoff.md) | 交接 | v6 现状快照与 pi／WeKnora 差距 |
| 2026-10-08 | [pre-T3 落地](2026-10-08-pre-t3-handoff.md) | 执行交接 | T3 之前的 lease／T1／T2 |
| 2026-10-08 | [子代理设计素材](2026-10-08-subagent-design-handoff.md) | 素材盘点 | 子代理设计的已核实素材 |
| 2026-10-09 | [Deferred loading：把工具 schema 移出前缀](2026-10-09-deferred-loading.md) | 文章 | 前缀缓存与工具 schema |
| 2026-10-12 | [溢出修复层一期落地](2026-10-12-overflow-handoff.md) | 执行交接 | 检出／救援链／截断检出 |
| 2026-10-16 | [溢出修复层二期 B2/B3](2026-10-16-overflow-b2b3-handoff.md) | 执行交接 | guard 救援链＋槽位落库 |
| 2026-10-19 | [多租户运行时现状交接](2026-10-19-多租户-handoff.md) | 现状交接 | 多租户全改后代码停在哪 |
| 2026-11-02 | [GAIA k=5：一个模型，两个 harness](2026-11-02-gaia-k5-两臂可靠性对照.md) | 文章 | tako／dsh 两臂 k=5 可靠性对照 |
| 2026-11-09 | [记忆两层方案演进](2026-11-09-记忆两层方案演进.md) | 演进记录 | 2026-11-07～08 的改稿过程；现行双模式方案以 doc/65 为准，本文不作施工真源 |
| 2026-11-14 | [异步委派、子代理与 DAG 讨论笔记](2026-11-14-异步委派与DAG讨论.md) | 讨论记录 | Todo／子代理／持久 Task／DAG 的概念分层与 Claude 对照；未形成改造拍板 |
| 2026-11-20 | [Flow arena 最终综合记录](2026-11-20-Flow-Arena最终综合.md) | 评审综合 | 85／86-GPT／86-ds 的评分、base、移植、拒绝项与静态验证；唯一候选落地真源为 doc/85 |
| 2026-11-23 | [用 QuickJS 的复杂性](2026-11-23-用QuickJS的复杂性.md) | 文章 | 自维护 WASM 构建链、C 层 rejection 补丁、整批求值协议与三层防护各自挡掉的故障；不作施工真源 |
| 2026-12-01 | [记忆抽取误升格排查](2026-12-01-记忆抽取误升格排查-handoff.md) | 排查交接 | 一条 workspace 记忆把程序生成的任务提示词当成「项目约定」的五步链路、postrun 抽取流程、`memory_items` 表设计速查与三个处置选项（未拍板）；记录不作施工真源 |
| 2026-12-06 | [tako-mem 方案交接与 doc/109 清空](2026-12-06-tako-mem方案交接与doc109清空-handoff.md) | 交接 | tako-mem 方案停在「等第一包施工包点头」；doc/109 曾被脚本清空，同日已从快照恢复；LiteLLM 本机 pip 未起；网关顺序定为先 Bifrost、不行再 Portkey |
| 2026-12-06 | [LongMemEval core 失败分桶](2026-12-06-longmemeval-core失败分桶.md) | 诊断 | core 287 题约 40%：extract_miss 111／partial 29／库内仍拒答 27／库内答错 6；处置未拍 |
| 2026-12-06 | [mem0 与 tako 抽取对照](2026-12-06-mem0与tako抽取对照.md) | 对照 | 对照 ref-agent/mem0 现行 additive 抽取与 tako 三段；Observation 锚点／保真／覆盖／merge／终问；`031748ae_abs` 应改终问不改抽取；改法未拍 |

## 子目录

带执行台账的变更记录放 `doc/log/<YYYY-MM-DD>-<方案名>/`：`README.md` 是该次变更的结论提炼，`tasks.md` 是冻结的执行记录（原 `tmp/<方案名>/todos.md`）。施工验收后按 AGENTS「施工包与留档」搬入：`build.md`（施工包原样 + 状态头，冻结）、`handoff.md`（施工期交接）、`evidence/`（验收证据）。

- [2026-11-03-文档归属重构](2026-11-03-文档归属重构/README.md)：`docs/` 并入 `doc/`、旧线归档与 `scripts/check-doc-layout.sh` 的落地记录。
- [2026-11-06-看板结果列](2026-11-06-看板结果列/README.md)：看板加 `result` 列 + 「标完成必须带结果」的拒写闸与三个读者（doc/41 §5.1）。
- [2026-11-27-92-Flow项目进程与用户触发恢复](2026-11-27-92-Flow项目进程与用户触发恢复/README.md)：Flow v2 执行与恢复链施工留档（build + handoff + curl 取证 evidence）。
- [2026-11-27-93-Flow通知中心](2026-11-27-93-Flow通知中心/README.md)：Flow 通知中心收口交接留档（该批无独立施工包，通知层随 92 施工）。
- [2026-11-27-95-flow-net-hitl](2026-11-27-95-flow-net-hitl/README.md)：联网 HITL 三档策略与输出约束施工留档（build + handoff + 活体 evidence）。
- [2026-11-28-95-flow-takeover-recovery](2026-11-28-95-flow-takeover-recovery/README.md)：恢复轮「去会话处理」拍施工留档（build + 活体／浏览器 evidence）。
- [2026-11-28-96-map-agent-结果身份](2026-11-28-96-map-agent-结果身份/README.md)：map_agent 结果身份与组内序号校验修复留档（commit 5848add）。
- [2026-11-30-104-dialogue](2026-11-30-104-dialogue/README.md)：doc/104 批次 1 · Dialogue 迁出施工留档（build + 验收记录；8/8 活体、契约 681 过、六端点逐字节一致）。
- [2026-11-28-98-Flow收尾超时与结果可见性](2026-11-28-98-Flow收尾超时与结果可见性/README.md)：cleanupCtx／getMedia／Replay／spill 五件施工留档。
- [2026-11-28-Flow父会话可见性与spill诚实](2026-11-28-Flow父会话可见性与spill诚实/README.md)：read_flow 挂载放宽、通知入口对齐、spill 回执诚实三件施工留档。
- [2026-11-28-施工环境清理](2026-11-28-施工环境清理/README.md)：测试残留进程／任务库／tmp 死件清理执行台账（含删库全量清单 evidence）。
