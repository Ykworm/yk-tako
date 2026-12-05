import { test, expect, type Page } from '@playwright/test'
import { login } from './helpers'

// 帧面走流的 e2e（施工包 §11.2 新增 7 条；doc/31 §11）。
//
// 认证走真引擎（登录与 /api/events 不拦），对话面读接口全部用 page.route 替身：
// 会话状态、log、等人行、POST /api/runs 与 GET /api/runs/<id>/stream。
//
// 流替身只有两种形态（都是 page.route，不起额外服务）：
//   · 一次性 body —— route.fulfill 给完整 SSE 字节，浏览器读完即断流，前端按 D4 走重连；
//   · 挂住不响应 —— 连接一直开着，既不推帧也不结束（用例 4／5 需要「流不结束」）。
// 帧必须写成 `id: N\nevent: frame\ndata: <Frame JSON>\n\n`、gone 写成 `event: gone\n\n`——
// 前端订阅的是命名事件，写成默认 message 就一条也收不到。
//
// 已实跑验证的前提（证据 tmp/31-前端切流/evidence/s3-probe.log、s3-probe2.log）：
//   route.fulfill 能喂 EventSource 的命名事件；处理器里同步 close() 能挡住浏览器自动重连；
//   挂住的 route 在 close() 后发 requestfailed(net::ERR_ABORTED)；一次性 body 读完会触发 error。
//
// 一条约束来自实现：收口后 probeLive（每 5s）会再查一次会话状态，liveRunId 还在就会重新接管、
// 凭空多出第二条流。所以 log 替身一旦供出定稿行，就把该会话的 liveRunId 置空——
// 这也符合服务端事实（终态帧是 EndRun 的 PG 事务提交后才推的，看到定稿行时那次挂起已经放行）。

const A = 's_rs_a'
const B = 's_rs_b'
const W = 'w_rs'
const RUN = 'r_rs'
const TITLE_A = '流式会话 A'
const TITLE_B = '流式会话 B'

type Deferred = { promise: Promise<void>; resolve: () => void; done: boolean }
function deferred(): Deferred {
  let release!: () => void
  const promise = new Promise<void>((r) => {
    release = r
  })
  const d: Deferred = {
    promise,
    resolve: () => {
      if (!d.done) {
        d.done = true
        release()
      }
    },
    done: false,
  }
  return d
}

type LogRow = {
  runlogOffset: number
  runId: string
  role: 'user' | 'assistant'
  agent: string
  text: string
  messageId?: string
}

type FrameLike = Record<string, unknown>

/** 一条流的替身计划：body 缺省 = 挂住不响应。 */
type StreamPlan = {
  body?: string
  /** 请求到达时同步执行：挂起这次响应、改 log 行（模拟服务端 EndRun 已落库）。 */
  onRequest?: () => void
  /** fulfill 之前先等它——把这条流的帧压到指定时刻。 */
  gate?: Deferred
}

type Ctl = {
  /** 每个会话当前返回的 liveRunId。 */
  live: Record<string, string>
  /** /log 当前能供出的行（run 还在跑时为空，收口时才有定稿行）。 */
  logRows: LogRow[]
  /** 第 N 条 /stream 请求用哪个计划；越界复用最后一个。 */
  streams: StreamPlan[]
  holdStatus: boolean
  statusGate: Deferred | null
  holdLog: boolean
  logGate: Deferred | null
  /** 第 N 次 POST /api/runs 的返回。 */
  postRuns: Array<{ runId: string; sessionId: string }>
  streamHits: number
  statusHeld: number
  logHeld: number
  /** 供出过 assistant 定稿行的 /log 页数——一次收口链只应有一页。 */
  logFinal: number
}

function newCtl(init: Partial<Ctl> = {}): Ctl {
  return {
    live: {},
    logRows: [],
    streams: [{}],
    holdStatus: false,
    statusGate: null,
    holdLog: false,
    logGate: null,
    postRuns: [],
    streamHits: 0,
    statusHeld: 0,
    logHeld: 0,
    logFinal: 0,
    ...init,
  }
}

/** 帧面 SSE 字节：frame 带 id 与命名事件，gone 只有事件名。 */
function sse(items: Array<FrameLike | 'gone'>): string {
  let out = ''
  let id = 0
  for (const it of items) {
    if (it === 'gone') {
      out += 'event: gone\n\n'
      continue
    }
    out += `id: ${++id}\nevent: frame\ndata: ${JSON.stringify(it)}\n\n`
  }
  return out
}

/** 一场已结束 run 在 log 里的两条行：提问 + 定稿。 */
function finalRows(text: string, runId: string = RUN): LogRow[] {
  return [
    { runlogOffset: 1, runId, role: 'user', agent: '', text: '提问', messageId: 'm_q' },
    { runlogOffset: 2, runId, role: 'assistant', agent: '', text, messageId: 'm_a' },
  ]
}

async function mockRunStream(page: Page, ctl: Ctl): Promise<void> {
  const json = (data: unknown) => JSON.stringify({ code: 0, message: '', data })
  await page.route('**/api/**', async (route) => {
    const url = new URL(route.request().url())
    const path = url.pathname

    if (path === '/api/sessions') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({
          sessions: [
            { id: A, title: TITLE_A, visibility: 'private', owner: true, createdAt: '2026-11-01T10:00:00Z', workspaceId: W },
            { id: B, title: TITLE_B, visibility: 'private', owner: true, createdAt: '2026-11-01T09:00:00Z', workspaceId: W },
          ],
        }),
      })
    }
    if (path === '/api/workspaces') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({
          workspaces: [
            { id: W, name: '流式项目', createdAt: '2026-11-01T00:00:00Z', visibility: 'private', owner: true, isDefault: true },
          ],
        }),
      })
    }
    if (path === '/api/runs' && route.request().method() === 'POST') {
      const next = ctl.postRuns.length ? (ctl.postRuns.shift() as { runId: string; sessionId: string }) : { runId: 'r_rs_new', sessionId: B }
      // 投递成功 = 这场 run 已经在跑：会话状态里 liveRunId 归它（否则状态定时器会把新流收掉）。
      ctl.live[next.sessionId] = next.runId
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({ runId: next.runId, sessionId: next.sessionId, messageId: 'm_echo' }),
      })
    }
    if (path.endsWith('/stream')) {
      const n = ctl.streamHits++
      const plan = ctl.streams[Math.min(n, ctl.streams.length - 1)]
      plan.onRequest?.()
      if (plan.gate) await plan.gate.promise
      if (!plan.body) return // 挂住不响应：流不结束
      return route.fulfill({ status: 200, contentType: 'text/event-stream', body: plan.body })
    }
    if (path.endsWith('/questions')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: json([]) })
    }
    if (path.endsWith('/subagents')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: json({ subagents: [] }) })
    }
    if (path.endsWith('/log')) {
      if (ctl.holdLog && ctl.logGate) {
        ctl.logHeld++
        await ctl.logGate.promise
      }
      const offset = Number(url.searchParams.get('runlogOffset') ?? '0')
      const rows = ctl.logRows.filter((r) => r.runlogOffset >= offset)
      const nextOffset = rows.length ? rows[rows.length - 1].runlogOffset + 1 : offset
      if (rows.length) {
        // 定稿行出现 = 这场 run 已结束：把它挂起的响应放行，别让 probeLive 重新接管。
        for (const sid of Object.keys(ctl.live)) {
          if (rows.some((r) => r.runId === ctl.live[sid])) ctl.live[sid] = ''
        }
      }
      if (rows.some((r) => r.role === 'assistant')) ctl.logFinal++
      return route.fulfill({ status: 200, contentType: 'application/json', body: json({ rows, nextOffset }) })
    }
    if (path.startsWith('/api/sessions/')) {
      const sid = path.slice('/api/sessions/'.length)
      if (ctl.holdStatus && ctl.statusGate) {
        ctl.statusHeld++
        await ctl.statusGate.promise
      }
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({
          liveRunId: ctl.live[sid] ?? '',
          runlogOffset: 0,
          lastRunStatus: '',
          lastRunId: '',
          workspaceId: W,
        }),
      })
    }
    // 其余（登录 / 租户 / /api/events / 单场 run 状态）照常打到真引擎。
    return route.continue()
  })
}

type Seen = { method: string; path: string }
function recordRequests(page: Page): Seen[] {
  const seen: Seen[] = []
  page.on('request', (r) => seen.push({ method: r.method(), path: new URL(r.url()).pathname }))
  return seen
}
const streamCount = (seen: Seen[]) => seen.filter((r) => r.path.endsWith('/stream')).length
const framesCount = (seen: Seen[]) => seen.filter((r) => r.path.endsWith('/frames')).length
const postRunsCount = (seen: Seen[]) => seen.filter((r) => r.path === '/api/runs' && r.method === 'POST').length
/** GET /api/runs/<id>（单场 run 状态）——只有收口在 log 里找不到定稿行时才会问。 */
const runStateCount = (seen: Seen[]) => seen.filter((r) => r.method === 'GET' && /^\/api\/runs\/[^/]+$/.test(r.path)).length

const sidebar = (page: Page, title: string) => page.locator('.recent-item').filter({ hasText: title })
const assistantText = (page: Page) => page.locator('.bubble.assistant .bubble-text')

async function openA(page: Page): Promise<void> {
  await sidebar(page, TITLE_A).click()
  await expect(page.getByLabel('消息')).toBeVisible()
}

test('1 帧走流不走拉', async ({ page }) => {
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      {
        onRequest: () => {
          ctl.logRows = finalRows('甲乙丙')
        },
        body: sse([
          { kind: 'start' },
          { kind: 'delta', text: '甲' },
          { kind: 'delta', text: '乙' },
          { kind: 'delta', text: '丙' },
          { kind: 'terminal', status: 'complete' },
        ]),
      },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)

  // 收口后气泡由 log 定稿行重建，文本仍是三段拼接。
  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('甲乙丙')

  // terminal 之后 5 秒内不再出现新的 /stream 请求（同步 close() 挡住了浏览器自动重连）。
  const before = streamCount(seen)
  expect(before).toBe(1)
  await page.waitForTimeout(5000)
  expect(streamCount(seen)).toBe(before)
  expect(framesCount(seen)).toBe(0)
})

test('2 断流后从第 1 帧重建、文本不重复', async ({ page }) => {
  const logGate = deferred()
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      // 第一条流只回一段 delta 就结束（没有 terminal）。
      { body: sse([{ kind: 'start' }, { kind: 'delta', text: '甲' }]) },
      // 第二条流从第 1 帧重放：两段 delta + terminal。
      {
        onRequest: () => {
          ctl.logRows = finalRows('乙丙')
          ctl.holdLog = true
          ctl.logGate = logGate
        },
        body: sse([
          { kind: 'start' },
          { kind: 'delta', text: '乙' },
          { kind: 'delta', text: '丙' },
          { kind: 'terminal', status: 'complete' },
        ]),
      },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)

  await expect.poll(() => ctl.streamHits).toBe(2)
  // 收口的 log 第一页被挂起：屏上还是实时段，文本恰为两段拼接，不是「甲 + 乙 + 丙」。
  await expect.poll(() => ctl.logHeld).toBeGreaterThan(0)
  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('乙丙')

  logGate.resolve()
  await expect(assistantText(page)).toHaveText('乙丙')
  expect(ctl.logFinal).toBe(1)
  expect(framesCount(seen)).toBe(0)
})

test('3 gone 走 log 收口', async ({ page }) => {
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      {
        onRequest: () => {
          // gone = 这场 run 的 runlive 键已不在（TTL 到期 / 从未存在）：run 早已定稿，
          // 会话状态里的 liveRunId 也早空了。
          ctl.live[A] = ''
          ctl.logRows = finalRows('定稿一行')
        },
        // 服务端 gone 的真实字节（server.go:1466/1482）：`event: gone\n\n`，没有 data 行。
        // 实测（evidence/s3-probe3.log）：浏览器按 SSE 规范不派发没有 data 的事件块，
        // 这里只会收到连接关闭的 error——所以这次收口由「断流 → 立刻查会话状态 → liveRunId 变空」
        // 完成，而不是由 gone 监听器。断言的是结果：气泡按 log 重建、之后不再开流。
        body: sse(['gone']),
      },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)

  // gone 之前屏上是空的实时段；收口后气泡按 log 重建。
  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('定稿一行')

  const before = streamCount(seen)
  expect(before).toBe(1)
  await page.waitForTimeout(5000)
  expect(streamCount(seen)).toBe(before)
  expect(framesCount(seen)).toBe(0)
})

test('4 切走关流、切回重建', async ({ page }) => {
  const ctl = newCtl({ live: { [A]: RUN }, streams: [{}] }) // 两条流都挂住不响应
  const seen = recordRequests(page)
  const ended: string[] = []
  const note = (name: string) => (r: { url(): string }) => {
    if (new URL(r.url()).pathname.endsWith('/stream')) ended.push(name)
  }
  page.on('requestfinished', note('finished'))
  page.on('requestfailed', note('failed'))
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)
  await expect.poll(() => ctl.streamHits).toBe(1)

  // 切到 B：后台实例 detach()，A 的流请求结束。
  await sidebar(page, TITLE_B).click()
  await expect.poll(() => ended.length).toBeGreaterThan(0)

  // 切回 A：reattach() 从第 1 帧重放，出现第二条流。
  await sidebar(page, TITLE_A).click()
  await expect.poll(() => ctl.streamHits).toBe(2)
  expect(streamCount(seen)).toBe(2)
  expect(framesCount(seen)).toBe(0)
})

test('5 永久停止会结束旧投递，不会卡住下一次发送', async ({ page }) => {
  const ctl = newCtl({
    live: { [A]: '' }, // A 没有活 run：第一条消息能投出去
    streams: [{}], // 两条流都挂住不响应
    postRuns: [
      { runId: 'r_first', sessionId: A },
      { runId: 'r_second', sessionId: B },
    ],
  })
  const seen = recordRequests(page)
  const streamEnded: string[] = []
  page.on('requestfailed', (r) => {
    if (new URL(r.url()).pathname.endsWith('/stream')) streamEnded.push('failed')
  })
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)

  // 第一条投递：POST 回来后 deliver 卡在 watchRun 上（流不结束）。
  await page.getByLabel('消息').fill('第一条')
  await page.getByLabel('发送').click()
  await expect.poll(() => ctl.streamHits).toBe(1)

  // 别的窗口删了这场会话：closeOnDeleted → stopWatchers() → stop() 必须结束旧等待。
  const tenantId = await page.evaluate(() => sessionStorage.getItem('tako.configure.tenant'))
  await page.evaluate((tid) => {
    const ch = new BroadcastChannel('tako.mutations')
    ch.postMessage({ sourceId: 'e2e-other-tab', tenantId: tid, evt: { type: 'session_deleted', id: 's_rs_a' } })
    ch.close()
  }, tenantId)
  await expect.poll(() => streamEnded.length).toBeGreaterThan(0)
  await page.waitForTimeout(200) // 让旧队列泵的循环退出（token 已失效）

  // 第二条消息：第二次 POST /api/runs 能发生，并挂上新流。
  await page.getByLabel('消息').fill('第二条')
  await page.getByLabel('发送').click()
  await expect.poll(() => postRunsCount(seen)).toBe(2)
  await expect.poll(() => ctl.streamHits).toBe(2)

  // 队列不残留旧消息：第一条不会被补投，排队提示也空了。
  await expect(page.locator('.hint.queue')).toHaveCount(0)
  await page.waitForTimeout(1000)
  expect(postRunsCount(seen)).toBe(2)
  expect(framesCount(seen)).toBe(0)
})

test('6 terminal 与状态落定竞争时只收口一次', async ({ page }) => {
  const streamGate = deferred()
  const statusGate = deferred()
  const logGate = deferred()
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      {
        onRequest: () => {
          ctl.logRows = finalRows('终稿')
          ctl.holdStatus = true
          ctl.statusGate = statusGate
          ctl.holdLog = true
          ctl.logGate = logGate
        },
        gate: streamGate,
        body: sse([{ kind: 'start' }, { kind: 'delta', text: '半截' }, { kind: 'terminal', status: 'complete' }]),
      },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)
  await expect.poll(() => ctl.streamHits).toBe(1)
  // 状态定时器的一拍已被挂起：接下来它和 terminal 帧会同时到达。
  await expect.poll(() => ctl.statusHeld).toBeGreaterThan(0)

  // 同一拍里放行 terminal 帧与「liveRunId 变空」的状态响应。
  ctl.live[A] = ''
  streamGate.resolve()
  statusGate.resolve()

  // 收口开始拉 log，第一页被挂起以制造重叠窗口；让第二次触发（若存在）也走完。
  await expect.poll(() => ctl.logHeld).toBeGreaterThan(0)
  await page.waitForTimeout(500)
  logGate.resolve()

  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('终稿')
  expect(ctl.logFinal).toBe(1) // 只启动一次 closeOut 的 log 拉取链
  expect(runStateCount(seen)).toBe(0) // 没有第二次收口走到「log 里没有定稿行」的分支

  // 再等过两个状态周期：没有第二次 terminal／状态触发带来的额外重建。
  await page.waitForTimeout(4000)
  expect(ctl.logFinal).toBe(1)
  expect(streamCount(seen)).toBe(1)
  expect(framesCount(seen)).toBe(0)
})

test('7 旧 error 延续和旧重连定时器不能覆盖新连接', async ({ page }) => {
  const statusGate = deferred()
  const stream2Gate = deferred()
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      // 第一条流回一段 delta 就断开；它的 error 延续会卡在状态查询上。
      {
        onRequest: () => {
          ctl.holdStatus = true
          ctl.statusGate = statusGate
        },
        body: sse([{ kind: 'start' }, { kind: 'delta', text: '甲' }]),
      },
      // 第二条流（切回后重建）：两段 delta + terminal，帧被挂起、连接已在。
      {
        onRequest: () => {
          ctl.logRows = finalRows('乙丙')
        },
        gate: stream2Gate,
        body: sse([
          { kind: 'start' },
          { kind: 'delta', text: '乙' },
          { kind: 'delta', text: '丙' },
          { kind: 'terminal', status: 'complete' },
        ]),
      },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)
  await expect.poll(() => ctl.streamHits).toBe(1)
  await expect.poll(() => ctl.statusHeld).toBeGreaterThan(0)

  // 切走再切回：第二条流建立。
  await sidebar(page, TITLE_B).click()
  await sidebar(page, TITLE_A).click()
  await expect.poll(() => ctl.streamHits).toBe(2)

  // 放行旧查询，并等过 3 秒重连窗口：旧 error 延续与它可能排的定时器都不能再动新连接。
  statusGate.resolve()
  await page.waitForTimeout(3500)
  expect(streamCount(seen)).toBe(2)

  // 放行第二条流：最终恰由它的 terminal 收口。
  stream2Gate.resolve()
  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('乙丙')
  expect(streamCount(seen)).toBe(2)
  expect(ctl.logFinal).toBe(1)
  expect(framesCount(seen)).toBe(0)
})

// 8 流半开（看门狗，doc/31 §11）：第一条流**连着、既不推帧也不报错**——服务端那半边已经死了，
// 中间那层代理把连接留着。浏览器收不到 FIN、EventSource 也不派发 error，页内既进不了
// 「断流重连」那条路（它等的是 error），状态查询又照常说 run 在跑 → 没有第二个信号会告诉你
// 「该重新接管了」。看门狗就是补这个信号：连着 8 拍（每拍 2s）没有新帧到过就重放重接管。
//
// 可观察结果：第二条流被建立，帧送到后正文出现在屏上（旧帧按 eventOffset 跳过，不会拼两遍）。
test('8 流半开：连着不推帧也不报错，看门狗自己重接管', async ({ page }) => {
  test.slow() // 看门狗要等满 8 拍（≈16s）：默认 30s 超时不够宽裕，放宽它。
  const ctl = newCtl({
    live: { [A]: RUN },
    streams: [
      // 第一条：挂住不响应（连接开着，既不推帧也不结束）。
      {},
      // 第二条（看门狗重放重接管）：把帧送来。
      { body: sse([{ eventOffset: 1, kind: 'delta', text: '补上的正文' }]) },
    ],
  })
  const seen = recordRequests(page)
  await mockRunStream(page, ctl)
  await login(page)
  await openA(page)

  // 第一条流挂着：一条帧都没到，屏上也没有正文。
  await expect.poll(() => ctl.streamHits).toBe(1)
  await expect(assistantText(page)).toHaveCount(0)

  // 看门狗：8 拍（≈16s）没有新帧 → 重放重接管 → 第二条流。
  await expect.poll(() => ctl.streamHits, { timeout: 30_000 }).toBe(2)

  // 新流把帧送到 → 正文出现（不清场：屏上原本的内容一个字都不动）。
  await expect(assistantText(page)).toHaveCount(1)
  await expect(assistantText(page)).toHaveText('补上的正文')
  expect(framesCount(seen)).toBe(0)
})
