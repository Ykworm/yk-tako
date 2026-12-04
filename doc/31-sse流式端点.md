# 31 · SSE 流式端点

> **性质**：现行契约与实现真源。
> **状态**：端点已于 2026-10-18 落地；**web 前端切流与「读满 W 重复推同一批帧」的修复已于 2026-12-05 落地**，做法、契约与证据见 §11。
> **原拍验收**：2026-10-18 A1–A3 施工 + 活体五场 + A4 doc 收口完成（当时单测 4 件、全量 runengine 15.1s 绿、vet 干净）。这些是当时的结果，不覆盖 2026-12-04 新发现的满 W 分支。
> **翻案标注**：`19v6-01` §0 纯拉段 + 新 §5、`19v6-90` 二次修订段、`doc/16` 能力表 7d 行。
> **翻案对象**：`19v6-01` §0 纯拉模型的「无 SSE、无长连接、无推送」句 + `19v6-90` 2026-10-02 二次修订（b2「删 SSE 走纯拉」）。
> **施工包**：`tmp/31-前端切流/施工包.md`（2026-12-05 已按包施工完；留档 `doc/log/2026-12-04-31-前端切流/` 由主 Agent 在用户验收后建）。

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

- **web 前端切流**：原拍刻意不做；**2026-12-05 已落地**（做法、契约与证据见 §11.2）。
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

这五场当时通过，但没有造出「连接建立时积压超过 W」的场景，所以不能作为满 W 分支正确的证据。2026-12-04 之后复现该分支必须用有界读取器，见 §11.1；修复后的机器验收由新增的 server／durable 单测与活体脚本承担：`scripts/acceptance/run_stream_live.sh`（curl 级，满 W 三场景）、`scripts/acceptance/run_stream_ui_live.sh` + `run_stream_ui_check.mjs`（浏览器级五场）、`scripts/acceptance/durable_chat_live.sh` 首场新增的存量流重放对账。

## 9. 原拍待拍项的最终裁定

1. **web 前端切不切流**：原拍不切；**2026-12-05 已切**（只换「生成中帧」的运输方式，见 §11.2）。
2. **tail／心跳节奏**：常数 150ms／15s，不开 `-sse-tail`／`-sse-heartbeat` 旗标。
3. **`retry:` 行**：不加；重连节奏由消费方控制。
4. **event 名**：`frame` / `gone` 两个，当前够用；新增事件名属于契约变更，不能借前端切流顺手增加。

## 10. 闭环：所以这解决了什么

外部消费方从「读懂三态 + 抄轮询样板 + 自管节奏」降为「一次 GET，读到 terminal 为止」；服务端从被动等问变为主动送达，且交付字节与拉路同形状、游标同源、收口仍以拉路对账——流上做的一切优化都不碰正确性。翻案代价被钉在最小：四 API 零改动，第五个端点是纯增量。

## 11. 2026-12-05 落地：满 W 重复推帧修复 + web 前端切流

2026-12-04 的复审确认了一个缺陷并写出施工包；2026-12-05 按包施工完成。本节记录**已落地的结果**，是这一段的现行真源；施工包原文（当时怎么施工的）留档在 `doc/log/2026-12-04-31-前端切流/`，由主 Agent 在用户验收后建。

### 11.1 满 W 重复推帧：已修

**不修会怎样（一场戏）**：外部消费方挂流看一场长回答。服务端每次最多读 W 条帧，读满说明还有积压，应当立刻推进游标再读一遍把存量追平。改之前 `server.go` 的流 handler 把「推进游标」写在「读满就立刻重读」之后，于是每读满一批，游标原地不动，下一轮读出来的还是同一批——消费方看到 `id: 1 2 1 2 1 2 …` 无限循环，永远等不到 terminal（复现：W=2、一场 7 帧的诊断测试，`tmp/31-前端切流/diag/run1.log`）。

**改了什么**：只有一处行为变化——`from = next` 移到 `if len(frames) == s.w { continue }` 之前（`server.go:1502`）。其余字节零变化：`GET /api/runs/{id}/frames` 不动，事件名仍是 `frame` / `gone`，`gone` 仍是 13 字节 `event: gone\n\n`。

**回归证据**：

- 单测 `TestRunStreamBacklogBeyondBatch`（Redis 路径）与 `TestDurableRunStreamBacklogBeyondBatch`（SQLite 路径）：修复前红、修复后绿（`tmp/31-前端切流/evidence/s1-red.log`、`s1-green.log`）；两条都用写入上限防止回归时挂死，断言 id 恰为 1..N、terminal 收尾、无重复。
- 活体 `scripts/acceptance/run_stream_live.sh`（`-batch-window 3`，所有流读取 4 MiB 硬上限）：金路径 id 严格 +1 连续、末块 terminal、terminal 后零字节、字节上限内收到服务端正常 EOF、帧总数与拉路按 `nextOffset` 翻页拉全的总数对账；续传 `Last-Event-ID: 2` → 首块 `id: 3`；不存在的 runId → 恰好 `event: gone\n\n`。31 条断言通过。
- `scripts/acceptance/durable_chat_live.sh` 首场 complete run 增加一次存量流重放，与既有 frames 拉取结果对账（17 帧、ids 1..17、terminal 后零字节、服务端 EOF）。

**已知边界（未改）**：`-batch-window 0` 时 `len(frames) == s.w` 在「runlive 键在、但这一拍没有新帧」时恒真，handler 会不睡空转。修复前后都如此（读代码得出，未实跑），超出施工包 S1 的字面范围，未改。

### 11.2 web 前端切流：已落地

**范围**：只换「对话页怎么看见一场 run 正在长出来」这一段运输方式——从每 150/400ms 轮询 `GET /api/runs/{id}/frames` 换成挂一条 `GET /api/runs/{id}/stream`。会话状态查询、log 历史与收口对账仍走拉路；Flow／Task 等其它轮询不在范围内。

**不换会怎样（一场戏）**：用户在对话页发一条长回答。模型调工具的那几秒一个帧都没有，前端仍按固定节奏发 `GET /frames`；后台还开着几个会话时，这份轮询按会话数翻倍。断网时 frames 一拉不动，页面挂着「拉不到帧」一直等到 run 跑完，才把全文一次性显示出来。改之后：服务端有帧就推，空等的那几秒前端不再为帧发请求（只剩每 2 秒一次的会话状态查询）；断流先标离线提示，恢复后自己接回来接着往下写。

**做法与理由**：

| 决定 | 做了什么 | 没它会怎样 |
|---|---|---|
| D1 运输 | 原生 `EventSource` 消费流端点，命名事件用 `addEventListener('frame'/'gone')`；帧处理代码（`applyFrame`）一个字不改 | 用 `onmessage` 收不到命名事件；动帧处理就得连带改收口对账 |
| D2 谁挂流 | 单标签页只让激活实例挂流；后台实例每 2 秒查一次会话状态（`STATUS_EVERY_MS`），被切回时重新接管 | 每个后台会话各挂一条流；浏览器对同一源的并发连接有上限（本包只依赖「有上限」这个事实，具体数值未实测），会把页面卡住 |
| D3 重新接管 | 一律关旧流、从第 1 帧重放，不用 `Last-Event-ID` | 续跑会重建 runlive，旧游标全部作废；带旧游标去接只会接到空 |
| D4 断流 | 不判死：关旧流并让序号失效（挡住浏览器自动重连——它会带 `Last-Event-ID`，与 D3 相悖）、标 offline、立刻查一次会话状态；没结束就 3 秒后重新接管（`STREAM_RETRY_MS`） | 断流就收口会把半截回答当定稿；放任自动重连会与「从第 1 帧重放」打架 |
| D5 收口与状态 | 状态查询独立定时且单Flight（`queryStatus` / `statusInFlight`）；收口单Flight（`settle` / `settling`），先同步关流、让序号失效、清两个定时器，再 await | terminal 帧与状态落定同时到会收口两次；两个状态查询并飞会互相覆盖判定 |
| D6 服务端 | 同批修满 W 重复推帧（§11.1），其余字节零变化 | 长回答的流永远到不了 terminal |
| D7 拉路参数 | 前端不再有 `pollFrames`；`eventOffset` 只剩 `api.ts` 里 `getFrames` 的形参（端点与函数都留着，桌面端与外部消费方照旧） | 留两套跟帧代码，改一处忘另一处 |
| D8 停止 | `stop()` 同步标 stopped、让序号失效、关流、清两个定时器，最后 `resolveOnce()` 结束等待 Promise；不收口 | 旧投递与队列泵悬置；切回来时旧 await 延续会改到新连接上 |

**连接序号**：每次新建、关闭或废弃一条流都递增 `attachment`；事件回调与重连定时器记下创建时的序号，触发时用 `isCurrent(seq, src)` 核对（令牌没变、观察者没结束、序号一致、就是当前那条流）。序号不一致 = 自己属于旧连接，不能改气泡、收口或再建流。

**四个动作**：

- `detach()`（切到后台）：同步关流、序号失效、清重连定时器；状态定时器留着（run 结束照样收口）；气泡 state 不动。
- `reattach()`（重新接管）：关旧流 → 序号++ → `loadQuestions()` → await 之后重新验身份 → 开新流并置 `awaitingReplay` → **重放的第一帧到达时**才清场（作废本场实时分段、清正文／思考／工具／用量、置 `streaming`）→ 之后按帧正常处理。触发点三个：后台实例被切回、断流后的重连定时器、状态查询恢复。
- `settle(terminalStatus)`（唯一一次收口）：先同步关流、序号失效、清两个定时器，再 `closeOut`（拉 log 整场重建）；之后到来的 terminal / gone / 状态结果只会见到已有 `settling`。
- `stop()`（永久废弃）：见 D8。

**事件动作表**：

| 流上的事件 | 前端动作 |
|---|---|
| `frame`，kind 不是 terminal | `applyFrame`（19v6-01 §2 的规则原样）；`question` 帧到达即封口当前段 |
| `frame`，kind = terminal | `settle(f.status ?? 'complete')` |
| `gone` | `settle(null)`（按 log 收口） |
| `error`（断流） | `onError`：关流、序号失效、标 offline、立刻查一次会话状态——已结束就收口；没结束就 3 秒后 `reattach()` |

**状态探测的三态**（`probeRun`）：`settled` = 这场 run 已结束（会话 `liveRunId` 变空或易主）；`live` = 还在跑；`unknown` = 连不上引擎（引擎挂了／断网／代理断了）。

**超出 D4 字面的两处实现修正**（施工中由浏览器级活体暴露，已修）：

1. **状态查询连不上时以前不标 offline**。原实现把查询失败当成「未结束」，收口时机交给流自己的 error 分支；可 SSE 连接半开着时一个 `error` 都不来（实测：kill -9 引擎后 30 秒内 run 流的 `EventSource` 无 error、状态查询全 500、页面无提示）。修法：探测改成三态，`statusTick` 在「连着两拍 `unknown` 且这两拍没有帧到过」时标 `offline`；恢复（`live` + 屏上是 offline + 没有重连定时器在等 + 新流不在等第一帧）时 `reattach()`。修复后实测：离线提示 4.0 秒出现并保持，正文 137 字全程不动。
2. **`reattach()` 以前先清场再开流**。服务端连不上时新流一个帧都拿不到，先清空会把用户已经看到的正文抹掉、还把状态改回 `streaming`（离线提示消失）。修法：清场（`resetLive`）推迟到重放的第一帧到达。实测：引擎重启后页内重新接管，run 流 1→2 条、重放帧到达、正文 79→107 字、状态回 `streaming`，约 17 秒后收口成 `interrupted` + 「继续这一轮」。

**已知边界（未改）**：

- `awaitingReplay` 只在关流与重放首帧两处清零。若新流半开（无帧、无 error）而状态查询正常，页内不会再重试接管（读代码得出，未实跑复现）。
- 服务端的 `gone` 是 13 字节 `event: gone\n\n`，**没有 data 行**；浏览器不派发没有 data 行的事件（实测），所以前端的 `gone` 监听器在真实浏览器里收不到。收口仍由「断流 → 状态查询」兜住；e2e 用例断言的是结果（气泡按 log 重建、之后不再开流）。

**回归证据**：`npm run typecheck` / `npm run build` / `npm test`（27/27）；Playwright `multisession.spec.ts` 7 条 + `run-stream.spec.ts` 7 条；`scripts/acceptance/run_stream_ui_live.sh` 五场（实跑 60 条断言全过，场景 3 与场景 4 的主框架导航实测都是 0 次）；`assert_contract.py`（REST 字节零变化）。原始日志是施工期证据，随留档归档。

**活体脚本里的断流机制**（两场不同，都量在页内）：

- 场景 3（断网恢复）：`context.setOffline(true)` 不拆已建立的 localhost SSE（实测：断网后帧照样推、气泡一直 `streaming`），只杀引擎时 Vite 代理也不主动关客户端连接，所以这一场靠停掉 Vite 让浏览器这侧的连接真断；而 Vite 客户端在 dev server 回来时会整页重载（实测），所以重启的那一台用 `server.ws: false` 让它探测不到 WebSocket、页面不重载。
- 场景 4（`kill -9`）：只杀隔离引擎、不停 Vite。离线提示来自「状态查询连不上」这条路径（run 流的 `EventSource` 多半半开着、一个 `error` 都不来）；租约过期后气泡变 `interrupted` + 「继续这一轮」，点它续跑收口。
- 两场都断言**主框架导航 0 次**，钉住「量到的是页内 `reattach`，不是重载后的 `activate`」。
