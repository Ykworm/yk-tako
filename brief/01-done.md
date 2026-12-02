# 已经做成了什么

> 叙事摘要。逐条状态与验收以 `doc/16` 为准。基线：2026-12-01。

## 一句话

tako 是多租户 **Agent 运行时**：人在对话里交代目标，引擎在云端（或本机引擎进程）里跑模型与工具；长活可以脱离当场对话，以持久 Task／Flow 继续，状态落在 PostgreSQL，不绑某个浏览器窗口。

## 核心循环已通

登录 → 发消息 → 调工具 → 收帧 → 记忆／召回 → 能显式续跑。  
成功、失败留痕、长对话折叠、崩溃后续跑这几条都有活体或契约验收。

## 按面列出的已落地能力

| 面 | 做成了什么 |
|---|---|
| 身份与隔离 | 注册登录、租户、成员邀请、会话归属、团队运行时装配 |
| 对话与流式 | run／帧契约、拉与 SSE、前端双游标 reconcile；多会话切走不打断 |
| 工具与围栏 | bash 沙箱（macOS seatbelt／Linux bwrap）、工作区文件围栏、同文件写防护、MCP 围栏、PII 脱敏（详述见 [04-runtime.md](04-runtime.md)） |
| 上下文 | 压缩、中途折叠、溢出救援、media 只存 path、用量可见（详述见 [04-runtime.md](04-runtime.md)） |
| 子代理 | coder／researcher 委派、折叠、持久档案与 resume |
| 多 Agent 编排 | 持久 Task、依赖推进、显式恢复、有界修订、继任组、工作区 shared／isolated、后台 bash job、路径账本 journey |
| Flow | Starlark Driver、独立子代理进程、`map_agent` 扇出、失败进 `waiting_user`、人回父会话接手、通知中心、联网 HITL、结果发布 |
| 记忆与检索 | 记忆双模式（pipeline／markdown）；历史对话 ES＋Milvus 混合检索 |
| 治理与验收 | 项目 content／runtime 容器、删除与清扫、OTel trace、统一响应信封、快闸＋活体验收 |

## 用户可见的两种干活方式

- **`/agent`（普通模式）**：主 Agent 逐轮协调；可同步委派子代理，也可派持久 Task／编排组（不是单独「DAG 模式」开关）。  
- **`/flow`**：模型写 Starlark 编排脚本，程序按中间结果推进；失败不自动续脚本，等人回会话再决定。

## 刻意没有当成「已完成 SaaS」的部分

计费、SSO、组织级审计导出等商业化项已拍不做。  
Kubernetes 生产编排、按任务配云主机、桌面客户端，属于后置，不算已落地。
