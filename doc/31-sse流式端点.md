# 31 · SSE 流式端点

> **性质**：现行契约与实现真源。
> **状态**：端点已于 2026-10-18 落地；**web 前端切流方案待点头、未施工**。2026-12-04 复审确认一项待修缺陷：积压超过单批上限 W 时，流会重复推同一批帧，见 §11。
> **原拍验收**：2026-10-18 A1–A3 施工 + 活体五场 + A4 doc 收口完成（当时单测 4 件、全量 runengine 15.1s 绿、vet 干净）。这些是当时的结果，不覆盖 2026-12-04 新发现的满 W 分支。
> **翻案标注**：`19v6-01` §0 纯拉段 + 新 §5、`19v6-90` 二次修订段、`doc/16` 能力表 7d 行。
> **翻案对象**：`19v6-01` §0 纯拉模型的「无 SSE、无长连接、无推送」句 + `19v6-90` 2026-10-02 二次修订（b2「删 SSE 走纯拉」）。
> **当前施工包**：`tmp/31-前端切流/施工包.md`（待点头；含满 W 修复、server／durable 回归与 web 切流，不是现行结果）。

## 1. 背景与动机：谁想要什么

动机（2026-10-18 用户拍）：**API 面通用流式**。tako 的 HTTP API 是产品面的一部分，外部消费方——curl 脚本、SDK、别的产品进程——要观测「一场 run 怎么跑」：回复怎么一个字一个字长出来、中间调了什么工具、什么时候定稿。web 前端只是众多消费方之一，不是这次的服务对象。

改造前（2026-10-18 之前）的四个 API 是纯拉：没有任何一条路能让服务端把「有新帧了」主动送到一个还挂在连接上的消费方手里。

## 2. 病灶：不做的具体后果（一场戏）

一个外部消费方想在终端里打字机式展示 tako 的回复。他必须自己写这个循环：

```
loop:
  sleep 300ms                                  ← 节奏他自己定
  GET /api/runs/r_1/frames?eventOffset=N       ← 他自己攒游标
  status==generating → 继续睡
  status==done      → 收口
  status==gone      → 转拉 log 对账            ← 三态语义他必须全懂
```

要正确跑通，他得先读完 19v6-01 §2 的全部字节规则（帧 kind 清单、nextOffset、单批上限 W、agent/model 字段、gone 转拉），再把这套样板抄进自己的语言。**每个集成方重写一遍**，抄错任何一处就是丢帧或死循环。（kind 清单会随机制增长——`usage` / `resume` 是后加的——**以 19v6-01 §2 的当下清单为准**，本文不复制它。）

轮询本身还有一笔税：300ms 间隔意味着绝大多数请求返回空批——白来的 HTTP 往返；拉长间隔省往返，实时性就掉。服务端明明知道「第 7 号帧刚压进去」，却只能等下一次轮询才说得出口。

OpenAI / Anthropic 的流式 API 证明这类产品的消费方期待是什么形状：**一次 GET，字节持续流出，读到底就完**。传输出行的问题不该摊派给每个消费方。

## 3. 与 10-02 b2 裁定的对质（为什么当时对、现在为什么不对）

当时拍的（19v6-90 二次修订）：每 delta 独占 `eventOffset` 后，它的唯一归宿就是续传游标；与其让流认游标、或维护「挂流 + 拉取双路合并」，不如删掉流，`runlive` 直接当拉取端点。

**当时对在哪**：那时 SSE 的定位是**唯一实时通道**——stream 与 frames 是两路状态源，客户端收流的同时还得拉 frames 补漏，两路合并的复杂度真实存在，删掉是对的。

**现在为什么不对**（用户 10-18 拍「流拉并存」）：流不再承担任何正确性职责——四 API 一字不动，断线恢复、新 tab、补历史、收口对账全部仍走拉。流只是**同一帧面的第二种运输方式**，交付的字节与 frames 端点逐字节同形状（见 §4）。所谓「双路合并」不需要回来，因为消费逻辑本来就只有一份（19v6-02 reconcile）：无论字节从流来还是从拉来，都喂给同一套「delta 追加、按 runId 对 log 收口、gone 转拉」。

**不变量一句话：拉是正确性，流是优化。** 流不承诺可靠送达——连接断了，中间的帧就丢了，服务端不补发（重连补发是消费方拿 Last-Event-ID 自己做的事，见 §4）。所以任何消费方的收口对账（拿 log 定稿行替换碎片气泡）都以拉路为准；流上收到 terminal 可以直接收口，也可以再拉一次 log 验一遍，消费方自己选。

黑话翻译：`eventOffset` 没有长出第二个含义。它还是「runlive 里的帧序号」，只是现在有两种读法——批量读（frames 端点）和逐条读（stream 端点）。api.ts 里「不存在统一 cursor 抽象」的注释继续成立：游标自始至终只有一个。

## 4. 端点契约：`GET /api/runs/{runId}/stream`（第五个 API）

**响应** `200 Content-Type: text/event-stream`。流 handler 与 frames 端点使用同一个存储原语 `Store.ReadFrames`：server 模式的帧真源是 Redis LIST `tk:runlive:<runId>`，durable 模式是 SQLite 表 `durable_live_frames`。**流上没有新帧形状**：kind 词表以 19v6-01 §2 的当下清单为准，字段逐一相同（含 `agent` / `model`，子代理帧原样带出，消费方自己决定渲染与否），本文不复制会随机制增长的 kind 清单。

SSE 字节格式（每帧一个 event）：

```
id: 2
event: frame
data: {"eventOffset":2,"kind":"delta","agent":"","model":"deepseek/deepseek-flash","text":"我查一下"}

id: 6
event: frame
data: {"eventOffset":6,"kind":"terminal","agent":"","model":"","status":"complete"}

```

- `id:` = 该帧的 `eventOffset`。重连 = 带 `Last-Event-ID: N` 头重新 GET，服务端从 offset > N 继续——**不是流自己另认游标，是同一个游标的第二种读法**。
- `event: gone`：连接建立时临时帧存储已不存在或已过期（含「从未存在」与「TTL 过期」，与 frames 的 200 `gone` 同语义、故意不区分）→ 推一条后关闭。
- **terminal 帧推完服务端主动关连接**：run 结束 = 流的自然终点（complete / error / stopped 同）。
- **心跳**：每 15 秒写一行 SSE 注释 `: ping`（无 data，EventSource 自动忽略），防 NAT / 代理掐闲连接。10-02 删心跳是因为纯拉无连接可掐；流模式下没有它，60 秒无字节的连接死在中间层，消费方看到的是「无声断流」。原拍施工裁定为常数：tail 150ms、心跳 15s，**没有** `-sse-tail`／`-sse-heartbeat` 启动旗标。
- **W 不限制整条流的总帧数**，也不改变 SSE 的事件块形状；handler 内部仍每次最多从 `ReadFrames` 读 W 条。每轮写完必须先把 `from` 推进到 `next`，再判断本批是否读满：读满表示可能还有积压，立即读下一批；未读满则 sleep tail。当前实现漏了满批分支的游标推进，是已确认缺陷，不是契约允许的行为，见 §11。
- 错误：本端点不回 404（未知 run = 200 + `gone`，同 frames）。建流之后服务端内部错误 = 直接断流——SSE 协议没有错误语义，消费方凭「连接断了且没收到 terminal」知道该重连。

## 5. 服务端机制（每步四问）

handler 就是一个循环（Gin + `http.Flusher`）：

1. **建流**：读 `Last-Event-ID`（缺省 0）→ `ReadFrames(ctx, runID, from, W)`。
2. **推存量**：读到的帧逐条写 `id/event/data` + flush；遇 terminal 或存储不存在时的处置同 §4。
3. **推进游标**：每批写完立刻 `from = next`，包括 `len(frames) == W` 的满批；否则下一次会重读同一区间。
4. **决定下一轮**：满批说明可能仍有积压，立刻再读；未满批且没 terminal → sleep tail 间隔（150ms）→ 回到第 1 步。

- **做什么**：把 runlive 的增长持续搬运到连接上，并让读游标始终跟在已经推送的最后一帧之后。
- **不做的后果**：不做 tail = 只推连接建立瞬间已有的帧，之后生成的全丢——流毫无用处；不做判终 = run 结束后连接永久挂着空转；满批不推进游标 = 反复发送头 W 帧，永远到不了 terminal。
- **输入从哪来**：`ReadFrames` 背后的 runlive——worker 每枪 drain 合并后压帧的那份真源（POST 事务建、收尾设保留窗）。流不碰 worker 内部、不订任何进程内事件。
- **输出到哪去**：消费方的 SSE 解析器 → 交给与拉路相同的 reconcile 逻辑（§3）。

**tail 用定时 `ReadFrames`，不用事件通知**，理由挂 AGENTS.md 硬规矩：进程内 chan / pubsub 的等待者上线即失效。对 server 模式，定时读共享 Redis 天然多副本安全——任何副本都能服务任何 run 的流，零粘性路由、零每连接状态（offset 就是游标本身）。代价：每条 server 流每 150ms 一次 LRANGE 空转，连接数上去后这笔账实测再算；Redis pub/sub 唤醒登记为**演进方向**（§7），本拍不做。durable 模式用同一个 handler 定时读本机 SQLite，不套用 server 的多副本与 Redis 成本论述。

## 6. 边界情形

| 情形 | 行为 |
|---|---|
| run 不存在 / 临时帧已过期 | 200 + `gone` 事件 + 关（与 frames 的 200 `gone` 同语义） |
| 连接建立时 run 已 terminal | 存量推完（含 terminal）即关 |
| 消费方读得慢（回压） | Write 阻塞 → tail 停摆，不丢帧；断开重连从 Last-Event-ID 补 |
| 连接中途断（客户端侧） | 服务端 ctx 取消即退出，无清理义务——每连接零状态 |
| 连接中途断（服务端侧） | 同上断流；消费方重连补发 |
| error / stopped 结局 | terminal 帧照推（status 字段区分），推完关 |
| 子代理委派帧 | 原样推（带 `agent`/`model`），消费方自决渲染 |

## 7. 原拍不做与后续状态

- **web 前端切流**：原拍刻意不做；2026-12-04 已形成独立施工包，**待点头、未施工**，完成线见 §11.2。
- **会话级流 / 多 run 聚合流 / 历史流**：仍不做。历史回放走 log 端点，流只管「生成中」这一段。
- **鉴权**：不再留作待做项；现行端点挂统一 `authn` 与 `viewRun` 可见性检查，Bearer／Cookie 规则以 19v6-01 的认证前置节为准。**压缩**不在本拍；`Last-Event-ID` 存量重放是本端点既有契约，不另扩历史流。
- **Redis pub/sub 唤醒 tail**：server 模式的演进方向，空转成本实测后再议；本拍不做。

## 8. 原拍验收记录（2026-10-18）

当时启动 `go run ./cmd/yktako -engine 127.0.0.1:<port>`，逐条手打：

1. **金路径**：`curl -N http://…/api/runs/r_x/stream`（POST /api/runs 后立刻挂上）→ `start` → `delta…` → `terminal`，terminal 后连接自动关闭。
2. **断线续传**：中途 Ctrl-C，重连 `-H "Last-Event-ID: <N>"` → 首帧 `eventOffset` = N+1，直到 terminal。
3. **gone**：对一个已过期 runId stream → 一条 `event: gone` 后关闭。
4. **error 结局**：构造 error run，stream 全程 → terminal 帧 `status:"error"`，连接关闭。
5. **心跳**：长工具执行中挂 20s → 至少一条 `: ping`。

这五场当时通过，但没有造出「连接建立时积压超过 W」的场景，所以不能作为满 W 分支正确的证据。2026-12-04 之后复现该分支必须用有界读取器，见 §11.1；修复后的机器验收由施工包新增的 server／durable 单测与活体脚本承担。

## 9. 原拍待拍项的最终裁定

1. **web 前端切不切流**：原拍不切；现进入独立施工包，待点头、未施工，见 §11.2。
2. **tail／心跳节奏**：常数 150ms／15s，不开 `-sse-tail`／`-sse-heartbeat` 旗标。
3. **`retry:` 行**：不加；重连节奏由消费方控制。
4. **event 名**：`frame` / `gone` 两个，当前够用；新增事件名属于契约变更，不能借前端切流顺手增加。

## 10. 闭环：所以这解决了什么

外部消费方从「读懂三态 + 抄轮询样板 + 自管节奏」降为「一次 GET，读到 terminal 为止」；服务端从被动等问变为主动送达，且交付字节与拉路同形状、游标同源、收口仍以拉路对账——流上做的一切优化都不碰正确性。翻案代价被钉在最小：四 API 零改动，第五个端点是纯增量。

## 11. 2026-12-04 复审与待施工项

### 11.1 已确认缺陷：读满 W 后重复推同一批

用 `go test -overlay` 在不改工作树的情况下挂入诊断测试：W=2，一场 run 造 start + 5 个 delta + terminal，共 7 帧。写入器最多接受 40 次写，防止死循环挂住测试。实际写出的 id 序列是：

```text
1 2 1 2 1 2 1 2 …（直到写入上限）
```

证据在 `tmp/31-前端切流/diag/run1.log`。原因是 `server.go` 的流 handler 在 `len(frames) == W` 时直接 `continue`，而 `from = next` 放在其后；满批路径没有推进游标，也没有 sleep，因此会全速重复头 W 帧。既有 4 个流单测每场只有 3 帧，没有覆盖这一分支。

待施工修法只有一处行为变化：**把 `from = next` 移到满批判断之前**。完成线不是只跑原诊断，而是：

- 先新增 `TestRunStreamBacklogBeyondBatch` 与 `TestDurableRunStreamBacklogBeyondBatch`，分别走 Redis 和 SQLite，留下同名测试修复前红、修复后绿；
- 两条测试都以写入上限防止回归时挂死，断言 id 恰为 1..7、terminal 收尾、无重复；
- 真实端点复现与修复后复跑都使用字节数／事件块数硬上限，不能只设 120 秒时间上限后持续落文件；
- `run_stream_live.sh` 对 server 做流／拉全帧对账，`durable_chat_live.sh` 对 durable 增加 complete run 的流重放对账。

### 11.2 web 前端切流：方案已写，未点头、未施工

施工包把「把现在的拉取改为 SSE」限定为对话页观察生成中帧的运输方式；会话状态查询、log 历史与收口仍走拉，Flow／Task 等其它轮询不在范围内。设计要点如下，详细步骤与完成线以 `tmp/31-前端切流/施工包.md` 为准：

- 使用原生 EventSource，但命名事件必须 `addEventListener('frame'/'gone')`，不能用 `onmessage` 接收它们。
- 单个标签页只让激活实例挂流，后台实例每 2 秒查会话状态；切回时从第 1 帧重放。这个上限不跨标签页，不宣称解决整个浏览器的 HTTP/1.1 连接上限。
- web 重连从第 1 帧重建，不使用 `Last-Event-ID`；外部消费方的续传契约不变。跨入口续跑会重建 runlive，旧流不能自动发现，这是当前轮询也存在的边界。
- `detach()` 只停止跟帧；`stop()` 必须关流、清定时器并结束等待 Promise，否则旧投递和队列泵会悬置。
- terminal／gone／状态落定共用单Flight `settle`，状态查询也单Flight；每次重建连接递增序号，旧事件、旧 await 延续和旧重连定时器不得修改新连接。
- Playwright 除金路径、断流、gone、切走切回外，还必须覆盖永久停止后继续发送、terminal 与状态落定竞争、旧重连回调覆盖新连接三条回归。
- server 与 durable 共用同一 HTTP 契约和前端；落地时同步更新 doc/106，不能用 Redis-only 的描述代替 durable 验收。

本节记录的是**待施工方案与已确认缺陷**，不是落地结果；施工、机器验收和用户验收完成后才能改写为已落地。
