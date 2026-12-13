# internal/media — 媒体域（doc/32）

入口媒体的校验与落盘、占位行的渲染与解析、发送侧的还原包壳、图片 token 计价。
内核（`internal/runengine`）不 import 本包：接本包只靠 `runengine/media_ports.go` 里的五个注入点，
由 `internal/app` 在 `init` 里装配（nil = 未装配）。本包只用内核的导出符号，不持有
`*runengine.Store` / `*Server` / `*Worker`。

## 入口点 × 共享规则 × 额外边界

| 入口点 | 谁调 | 共享规则 | 额外边界 |
|---|---|---|---|
| `IngestImagesAt(mediaDir, images, seqStart, relPrefix, quota)` | 内核 postRuns（注入点 `runengine.IngestImagesAt`） | 一批 ≤4 张、单张 ≤5MB、mime 在白名单；任一项不合法整批拒收（调用方回 400）；返回每图一行的占位块 | 落盘在抢 run 之前：409/500 时工作区目录里可能多出内容寻址文件，落库面仍是空的 |
| `ParseSessionMediaPath(path)` | 内核 `getMedia`、`resolveReadMediaPath`（注入点） | 先 Clean 再认 `workspaces/<wid>/`；`sessions/...` 与 `.media/...` 不命中 | `workspaces/<可见>/../<别人>` 会清成别人的 wid：调用方必须按清完的 wid 做可见性检查，不能按第一段放行 |
| `MediaReceiptPlaceholder(relPath, mime, size, shaHex)` | 内核 `read_media_file` 工具（注入点） | 与入口占位同字段面（path/mime/size/sha）、句尾不同 | 句尾不带「再调 read_media_file」——回执的读者就是刚调完的模型，指回自己会打转 |
| `AnnotateMediaTokens(ctx, rows, box, resolve)` | 内核 prepare / midfold / guard（注入点） | 先把每行 `MediaTokens` 清零，再只给这一枪还会发出去的图标价；只有 Vision + 厂商 deepseek 才计价 | 同一 `path+sha` 一场 run 只读一次盘（价格记在 box 里） |
| `NewRestoreHandler(resolve)` | 内核 `worker.withMediaRestore`（注入点） | 原 input 切片与原消息对象零修改；没有可还原内容时原样返回原切片 | 挂在 guard 之后、崩溃账本之前——handler 链的顺序是行为，不许挪 |
| `ClearSessionMedia(root)` | 入口经 `app.ClearSessionMedia` | 只删 `tenants/<tid>/sessions/<sid>/.media` 这一层 | `workspaces/` 下的 `.media` 与会话里的其他文件不动 |

`resolve`（路径解析）由内核造：worker 里的 `readMediaPathResolver(store, workspace, workspace)`，
与 `read_media_file` 是同一把路径解析；本包单测用内核导出的 `runengine.JobRootMediaPathResolver(root)`
（同一个解析口、签名里不带 `*Store`）。`box`（run 级发送记账）是内核的 `MediaSendBox`，
本包内叫 `SendBox`（别名）。

## 契约表达不了的不变量

1. **内容寻址幂等**。盘名 = sha256 前 16 位 + 规范扩展名（jpeg 收进来统一落 `.jpg`），用 `O_EXCL` 创建：
   同字节重投时文件已存在即跳过，不报错、盘上仍一份。用户上传的原始文件名只进占位行的 `name=` 列，不做盘名。
2. **发送记账的提交点**。user 图与工具图都要等 root 成功回复才算发过：`Generate` 成功即提交；
   `Stream` 的提交点在 worker 的 drain 分支（不在包装层）。失败的枪不提交，下一枪仍还原。
   同一个 box 里 user 图只发第一枪，工具图按 `ToolCallID` 各发一次；新 box（续跑 / 接管）不继承已发标志。
3. **没有 box 时不去重**。旁路调用（启动自检、单测）拿不到容器，此时每次都还原——去重只在有容器时成立。
4. **召回块边界**。只解析第一个 `<memory-context>` / `<dialogue-context>` 之前的正文；块里恰好出现的占位文本
   不读盘、不还原（记忆内容不该被当成附件）。
5. **工具图的两重校验**。既要 assistant 消息里 `ToolCallID → read_media_file` 的映射存在，
   又要这行本身是「已按路径读取」回执。映射缺失按不还原处理，连盘都不读——PDF 正文可以把回执句原样印出来。
6. **价格缓存与换文件**。`path+sha → token` 记在 box 里；占位写完后文件被换掉时，这里仍按原尺寸计价
   （单图最多 1024），发送侧会因 sha 不符跳过，不会把错图发给模型。

## 这包不提供什么

- 不做路径可见性：工作区看不看得见由内核的 `Store.VisibleWorkspace` 判，本包只拿到一个 `resolve` 函数。
- 不持有数据库、不建表、不起后台循环（doc/104 §1.2 的三条里本包一条都不占：媒体没有自己的表）。
- 不提供 `GET /api/media` 路由，也不造 `read_media_file` / `read_pdf_text` 工具——两者都在内核。
- 不改对话的落库面：媒体字节永远不进 model_history / runlog / 帧，对话里只有占位行。
