# 做成的部分是怎么做的

> 只讲承重机制，不代替 `doc/` 方案全文。基线：2026-12-01。

## 总原则

1. **PG 是业务真源**；Redis／事件流是叫醒与优化，客户端永远跟着重拉。  
2. **闸在库不在进程**：领取、租约、唯一约束按多副本写，不假设单机。  
3. **对话里的同步活** 与 **可离开对话的异步活** 分开建模。

## 一场普通对话（run）

```text
POST /api/runs
  → worker 租约领跑
  → 模型 ↔ 工具循环，帧推给前端
  → 问答／方案审核落 run_questions（进程崩了也能接）
  → 定稿；崩溃后续跑由客户端显式触发（引擎不自动巡检半截 run）
```

工具出站与写盘靠沙箱与工作区围栏硬挡；模型主动问人走 `ask_user`／`submit_plan`，不做「框架替模型拦一切」的审批闸。

## 持久 Task（异步工作项）

问题：同步子代理绑在父 run 上，父停子停；多件活没有独立身份、依赖与交付。

做法：

```text
主 Agent 创建 Task 或编排组（节点 + 依赖边）
  → 调度按依赖 Claim
  → 每件 Task 独立执行 session／run
  → 结果结构化提交；整组单次交付回来源会话
  → 中断 → interrupted → 显式 resume（同 run epoch+1 一类接管）
```

工作区：LLM 只声明 `shared`／`isolated`；Git 或目录副本由 WorkspaceProvider 按真实项目形态实现，Git 字段不进 Task 业务表。

这与 Pi Durable／Grok 的 task session **骨架同类**（异步、落库、人可走开、醒了能接），产品对象是独立工作项，还可组依赖与任务页。

## Flow（程序化编排）

问题：协调规则稳定、要按中间结果动态并行拆分时，不适合每步都叫醒主模型改图。

做法：

```text
/flow → 规划提交 Starlark
  → 调度 Claim → Driver → 脚本宿主
  → agent／map_agent 起独立子代理进程
  → 任一失败：在途收尾，后续不启动 → waiting_user
  → 人回父会话：看板 Task 修完，或 recoveryOf 新 Flow，或放弃
```

不做同脚本自动回放、不做引擎内静默续跑。密钥经 Driver 内 call 级代理贴钥，不进子代理环境。

## 记忆与对话检索

- **记忆**：pipeline（PG 两层＋抽取）或 markdown 直写；对话里按需召回。  
- **历史对话**：chunk 出库 → Outbox／Redpanda → ES 词法＋Milvus 向量 → RRF 合并注入；零命中不硬塞。

## 横切运行时（压缩／沙箱／权限／文件竞争）

主线编排之外，生产能否长期跑还取决于上下文会不会撑爆、工具会不会越界、谁能看见数据、多写者会不会互抹。  
这些在 [04-runtime.md](04-runtime.md) 单独展开（H5 第四个 tab），此处不重复。

## 怎么证明没写飘

- **快闸**：`go test` 钉契约字节。  
- **活体**：`scripts/acceptance/`，机器真源 `expected.json`，红了退出码非零。  
- 机制结构图：`doc/assets/` 五页 HTML。
