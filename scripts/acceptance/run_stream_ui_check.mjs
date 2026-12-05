#!/usr/bin/env node
// run_stream_ui_check.mjs —— web 前端切流的**浏览器级**活体验收（doc/31 §11.3(b)）。
//
// 验的是一件事：**web 对话页观察一场 run 的生成过程，走的是 SSE 流
// （GET /api/runs/{id}/stream），不是轮询拉帧（GET /api/runs/{id}/frames）**。
//
// 形状照 flow_takeover_ui_check.mjs：shell 起隔离环境 → 把随机账号写进 0600 的临时文件 →
// node 本文件 --base --web-base --auth-file --evidence-dir → 逐条打 PASS/FAIL →
// 有 FAIL 则退出码非零（shell 侧还会 grep '^FAIL' 兜一道）。
//
// 五场（施工包 §11.3(b) 原文）：
//   1 金路径：出现 GET /api/runs/<id>/stream 且响应头 content-type 是 text/event-stream；
//     全程零 /frames 请求；收口前气泡文本至少被观察到两次不同长度（逐字到达，
//     不是收口一次性出现）；收口后页面文本 = GET /api/sessions/<sid>/log 里 root 的 assistant 行。
//   2 刷新重建：run 进行中 reload → 半截气泡重新出现 → 收口。
//   3 断网恢复：生成中 context.setOffline(true) → 出现离线提示「拉不到帧，改看会话状态」；
//     setOffline(false) → 5 秒内重新接管、文本继续增长；最终文本与 log 定稿行逐字相等；
//     **本场主框架导航 0 次**（断流与恢复都在页内，没有整页重载）。
//   4 kill -9：生成中杀隔离引擎 → offline；租约过期后气泡变「继续这一轮」（不是一直转圈）；
//     重启引擎 → 点「继续这一轮」→ 收口；**本场主框架导航 0 次**。
//   5 单标签页并发连接：同一标签页开 5 个会话各投一条长回答；稳态在飞 run 流请求数 ≤ 1；
//     期间 GET /api/sessions/<sid> 持续有响应；5 场全部收口；逐个切回时按「该实例是否仍有活 run」
//     分别断言「新开一条 /stream 并重建」或「直接展示定稿、不再开流」。
//
// 纪律：每处等待都有上限，超时判红；不靠 sleep 碰运气；不打印令牌/密码/账号；
// 截图与逐场日志落在 --evidence-dir。
import { readFileSync, mkdirSync, writeFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { execFileSync, execSync } from 'node:child_process'

const require = createRequire(new URL('../../yk-tako-eino/web/package.json', import.meta.url))
const { chromium } = require('@playwright/test')

function arg(name, fallback) {
  const index = process.argv.indexOf(`--${name}`)
  if (index < 0) {
    if (fallback !== undefined) return fallback
    throw new Error(`missing --${name}`)
  }
  return process.argv[index + 1]
}

const engineBase = arg('base').replace(/\/$/, '')
const webBase = arg('web-base').replace(/\/$/, '')
const evidenceDir = arg('evidence-dir')
const authFile = arg('auth-file')
const enginePidFile = arg('engine-pid-file')
const engineRestartCmd = arg('engine-restart-cmd')
const engineCmdlineTag = arg('engine-cmdline-tag')
const vitePidFile = arg('vite-pid-file')
const viteRestartCmd = arg('vite-restart-cmd')
// 重启 Vite 但**不起 WS 服务**的那一条命令：Vite 一回来（默认带 WS），
// 客户端的 ping 探通就整页 reload()，量到的会是重载后的 activate 路径，不是页内 reattach。
const viteRestartNowsCmd = arg('vite-restart-nows-cmd')
const leaseWaitSec = Number(arg('lease-wait', '35'))
const timeoutSec = Number(arg('timeout', '300'))

mkdirSync(evidenceDir, { recursive: true })
const auth = JSON.parse(readFileSync(authFile, 'utf8'))

const TIMEOUT_MS = timeoutSec * 1000
const LEASE_WAIT_MS = leaseWaitSec * 1000

// ── 断言计数 ────────────────────────────────────────────────────────────────
let passed = 0
let failed = 0
const failures = []
function pass(label) {
  passed += 1
  console.log(`PASS ${label}`)
}
function fail(label) {
  failed += 1
  failures.push(label)
  console.log(`FAIL ${label}`)
}
function eq(label, expected, actual) {
  if (String(expected) === String(actual)) pass(label)
  else fail(`${label}: 期望 [${clip(String(expected))}] 实际 [${clip(String(actual))}]`)
}
function truthy(label, value, detail) {
  if (value) pass(label)
  else fail(`${label}${detail ? `（${detail}）` : ''}`)
}
function clip(s, n = 160) {
  const t = String(s ?? '')
  return t.length > n ? `${t.slice(0, n)}…（共 ${t.length} 字）` : t
}

// ── 小工具 ──────────────────────────────────────────────────────────────────
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

/** 等一个条件成立；超时抛错（由场次 catch 记成 FAIL）。 */
async function waitFor(label, fn, timeoutMs = TIMEOUT_MS, intervalMs = 200) {
  const deadline = Date.now() + timeoutMs
  let lastErr = ''
  while (Date.now() < deadline) {
    try {
      const v = await fn()
      if (v) return v
    } catch (e) {
      lastErr = e?.message ? String(e.message) : String(e)
    }
    await sleep(intervalMs)
  }
  throw new Error(`等待超时（${timeoutMs}ms）：${label}${lastErr ? `；最后一次错误：${lastErr}` : ''}`)
}

// ── 页面事实（照抄前端，不改前端） ───────────────────────────────────────────
const SEL = {
  identifier: 'input[name=identifier]',
  password: 'input[type=password]',
  composer: 'textarea[aria-label="消息"]',
  send: 'button[aria-label="发送"]',
  assistantText: '.bubble.assistant .bubble-text',
  offlineNote: '.bubble.assistant .note:has-text("拉不到帧，改看会话状态")',
  resumeBtn: '.bubble.interrupted .resume-btn',
  recentItem: '.recent-item',
}

// ── EventSource 记账：把「应用自己开/关了几条流」记下来 ────────────────────
// 为什么要它：浏览器把「旧请求结束」的通知排在「新请求开始」之后是**通知顺序**，
// 不是真并流。应用侧的真事实在它自己的 close()/构造顺序里——
// 切走时先 close 旧流、再开新流（chat.ts 的 activate → detach → closeStream → reattach）。
// 所以真实并流数看这份账，请求区间重叠看浏览器通知；两者不一致时用这份账解释。
const ES_PATCH = `(() => {
  const Orig = window.EventSource;
  if (!Orig || Orig.__takoPatched) return;
  const log = [];
  window.__esLog = log;
  function Patched(url, init) {
    const es = new Orig(url, init);
    const rec = { url: String(url), openedAt: Date.now(), closedAt: null };
    log.push(rec);
    const origClose = es.close.bind(es);
    es.close = function () {
      if (rec.closedAt === null) rec.closedAt = Date.now();
      return origClose();
    };
    return es;
  }
  Patched.prototype = Orig.prototype;
  Patched.__takoPatched = true;
  window.EventSource = Patched;
})()`

// ── 请求观测 ────────────────────────────────────────────────────────────────
function createTracker(page) {
  const streams = []
  const frames = []
  const sessionGets = []
  const runs = []
  const logs = []
  // 主框架导航次数：场景 3／4 要证明「断流与恢复都发生在页内，没有整页重载」。
  let navigations = 0
  page.on('framenavigated', (frame) => {
    if (frame === page.mainFrame()) navigations += 1
  })

  const isStream = (u) => /\/api\/runs\/[^/?]+\/stream(?:\?|$)/.test(u)
  const isFrames = (u) => /\/api\/runs\/[^/?]+\/frames(?:\?|$)/.test(u)
  const isSessionGet = (u) => /\/api\/sessions\/[^/?]+(?:\?|$)/.test(u)
  const isSessionLog = (u) => /\/api\/sessions\/[^/?]+\/log(?:\?|$)/.test(u)
  const runIdOf = (u) => (u.match(/\/api\/runs\/([^/?]+)\/stream/) || [])[1] || ''

  const lastOpen = (list, u) => {
    for (let i = list.length - 1; i >= 0; i--) {
      if (list[i].url === u && list[i].endedAt === null) return list[i]
    }
    return null
  }

  page.on('request', (r) => {
    const u = r.url()
    if (isStream(u)) {
      streams.push({
        url: u,
        runId: runIdOf(u),
        startedAt: Date.now(),
        endedAt: null,
        status: null,
        contentType: null,
        failed: false,
        failure: '',
      })
    } else if (isFrames(u)) {
      frames.push({ url: u, startedAt: Date.now() })
    } else if (isSessionGet(u) && r.method() === 'GET') {
      sessionGets.push({ url: u, status: null, failed: false, at: Date.now() })
    } else if (isSessionLog(u) && r.method() === 'GET') {
      // 页面侧观察者收口时会拉一次 log 对账（closeOut → drainLog）：这是「页面也知道
      // 这场 run 结束了」的可观察信号。
      logs.push({ sessionId: (u.match(/\/api\/sessions\/([^/?]+)\/log/) || [])[1] || '', at: Date.now() })
    }
  })

  page.on('response', async (r) => {
    const u = r.url()
    try {
      if (isStream(u)) {
        const rec = lastOpen(streams, u)
        if (rec && rec.status === null) {
          rec.status = r.status()
          const h = await r.allHeaders()
          rec.contentType = h['content-type'] || ''
        }
      } else if (isSessionGet(u) && r.request().method() === 'GET') {
        const rec = sessionGets.filter((s) => s.url === u && s.status === null).pop()
        if (rec) rec.status = r.status()
      } else if (/\/api\/runs$/.test(new URL(u).pathname) && r.request().method() === 'POST') {
        const j = await r.json()
        if (j?.data?.runId) {
          runs.push({ runId: j.data.runId, sessionId: j.data.sessionId, at: Date.now() })
        }
      }
    } catch {
      /* 读不到响应体/头就当这条记录没有内容，不影响其它断言 */
    }
  })

  page.on('requestfinished', (r) => {
    const rec = lastOpen(streams, r.url())
    if (rec) rec.endedAt = Date.now()
  })
  page.on('requestfailed', (r) => {
    const rec = lastOpen(streams, r.url())
    if (rec) {
      rec.endedAt = Date.now()
      rec.failed = true
      rec.failure = r.failure()?.errorText || ''
    }
    if (isSessionGet(r.url()) && r.method() === 'GET') {
      const srec = sessionGets.filter((s) => s.url === r.url() && s.status === null).pop()
      if (srec) {
        srec.status = -1
        srec.failed = true
        srec.failure = r.failure()?.errorText || ''
      }
    }
  })

  return {
    streams,
    frames,
    sessionGets,
    runs,
    logs,
    navigations: () => navigations,
  }
}

// ── API 侧读数（走引擎直连，Bearer 令牌只在内存里） ─────────────────────────
async function apiGet(path) {
  const res = await fetch(`${engineBase}${path}`, {
    headers: { Authorization: `Bearer ${auth.token}` },
  })
  const body = await res.json().catch(() => null)
  return { status: res.status, body }
}

/** 会话 log 里这场 run 的 root assistant 定稿行（agent 空的 assistant 行）。 */
async function rootAssistantRow(sessionId, runId) {
  const { body } = await apiGet(`/api/sessions/${encodeURIComponent(sessionId)}/log?runlogOffset=0`)
  const rows = body?.data?.rows || []
  const hit = rows.filter((r) => r.role === 'assistant' && !r.agent && (!runId || r.runId === runId)).pop()
  return { rows, hit }
}

async function sessionState(sessionId) {
  const { body } = await apiGet(`/api/sessions/${encodeURIComponent(sessionId)}`)
  return body?.data || {}
}

// ── 页面读数 ────────────────────────────────────────────────────────────────
/**
 * 最后一条 assistant 气泡：文本 + 状态。
 *
 * 状态从**气泡元素本身**的 class 取（bubble / assistant 之外的那一个就是 state）：
 * 最后一条 assistant 气泡**可能没有 .bubble-text**（比如正文还没渲染出来），
 * 从 .bubble-text 往上找祖先就会读不到状态，所以直接读气泡元素。
 * count === 0 时 state 为 null：那是屏上一条 assistant 气泡都没有
 * （整页重载后 DOM 被清空、reconcile 还没画出来时会这样）——不是「气泡没有正文」。
 *
 * raw 用 textContent（不是 innerText）：innerText 会把 <br> 与块边界算成换行，
 * 比对基准（renderLikeApp 的 textContent）不算——两边口径必须一样。
 * 也不能 trim：markdown 渲染结果末尾带一个换行节点，trim 一边就会差 1 个字符。
 */
async function lastAssistantBubble(page) {
  const bub = page.locator('.bubble.assistant')
  const n = await bub.count()
  if (n === 0) return { count: 0, text: '', raw: '', state: null }
  const el = bub.nth(n - 1)
  const state = await el.evaluate((node) => {
    const cls = [...node.classList].filter((c) => c !== 'bubble' && c !== 'assistant')
    return cls.join(' ') || null
  })
  const textEl = el.locator('.bubble-text')
  const tc = await textEl.count()
  const raw = tc > 0 ? await textEl.nth(tc - 1).evaluate((node) => node.textContent || '') : ''
  return { count: n, text: raw.trim(), raw, state }
}

/** 气泡面诊断：状态读不出来时把它打进日志，别凭猜改注释。 */
async function dumpBubbleDom(page) {
  return await page.evaluate(() => {
    const bubbles = [...document.querySelectorAll('.bubble')]
    const last = bubbles.length ? bubbles[bubbles.length - 1] : null
    return {
      bubbleCount: bubbles.length,
      assistantCount: document.querySelectorAll('.bubble.assistant').length,
      textCount: document.querySelectorAll('.bubble.assistant .bubble-text').length,
      lastClass: last ? last.className : '(no bubble)',
      lastTextLen: last ? (last.textContent || '').length : 0,
    }
  })
}

/**
 * 用**页面自己那条渲染管线**渲染一段文本（web/src/markdown.ts 的 renderSafe）：
 * 先在页面里 import 同一个模块（Vite 发的同一个模块，同一套 marked 定制），
 * 拿它的 textContent。这样「页面文本」与「log 定稿行」比的是同一件事，
 * 不受 Markdown 标记（标题符号、加粗、列表）影响。
 */
async function renderLikeApp(page, text) {
  const res = await page.evaluate(async (t) => {
    try {
      const mod = await import('/src/markdown.ts')
      const div = document.createElement('div')
      div.innerHTML = mod.renderSafe(t)
      return { ok: true, text: div.textContent, how: '页面内 /src/markdown.ts' }
    } catch (e) {
      return { ok: false, error: String(e?.message || e), how: 'none' }
    }
  }, text)
  if (res.ok) return res
  // 兜底：页面里没有那个模块路径（Vite 布局变了）时，用 web 依赖里的 marked+DOMPurify 复刻同一条管线。
  try {
    const markedUmd = readFileSync(
      new URL('../../yk-tako-eino/web/node_modules/marked/lib/marked.umd.js', import.meta.url),
      'utf8',
    )
    const purifyJs = readFileSync(
      new URL('../../yk-tako-eino/web/node_modules/dompurify/dist/purify.js', import.meta.url),
      'utf8',
    )
    await page.addScriptTag({ content: markedUmd })
    await page.addScriptTag({ content: purifyJs })
    const out = await page.evaluate((t) => {
      const div = document.createElement('div')
      div.innerHTML = window.DOMPurify.sanitize(window.marked.parse(t, { gfm: true, breaks: true, async: false }))
      return div.textContent
    }, text)
    return { ok: true, text: out, how: 'marked+DOMPurify 复刻管线' }
  } catch (e) {
    return { ok: false, error: `${res.error} / 兜底也失败：${e?.message || e}`, how: 'none' }
  }
}

/** 页面文本 vs log 定稿行：同一条渲染管线下逐字相等。 */
async function assertPageEqualsLog(page, label, sessionId, runId) {
  const { hit } = await rootAssistantRow(sessionId, runId)
  if (!hit) {
    fail(`${label}：log 里没有 root 的 assistant 定稿行`)
    return null
  }
  const bubble = await lastAssistantBubble(page)
  const pageText = bubble.raw
  const rendered = await renderLikeApp(page, hit.text)
  if (!rendered.ok) {
    fail(`${label}：拿不到同一条渲染管线（${rendered.error}）`)
    return null
  }
  if (rendered.text !== pageText) {
    fail(
      `${label}：页面文本 ≠ log 定稿行 —— log 渲染后 ${rendered.text.length} 字、页面 ${pageText.length} 字；` +
        `log 开头 [${clip(rendered.text, 60)}]，页面开头 [${clip(pageText, 60)}]`,
    )
  } else {
    pass(`${label}：页面文本 = log 里 root 的 assistant 行（${pageText.length} 字，逐字相等）`)
  }
  return { logText: hit.text, pageText, how: rendered.how }
}

// ── 登录 / 发送 ─────────────────────────────────────────────────────────────
async function login(page) {
  await page.goto(webBase, { waitUntil: 'domcontentloaded', timeout: 180000 })
  await page.locator(SEL.identifier).fill(auth.email)
  await page.locator(SEL.password).fill(auth.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 90000 })
}

async function send(page, text) {
  await page.locator(SEL.composer).fill(text)
  await page.locator(SEL.send).click()
}

// 提示词：要长（让正文逐字增长、run 跑得够久）、要纯文本（比对的是同一段正文）。
const LONG_PROMPT =
  '请写一篇约 3000 字的说明文，介绍长江三角洲的地理、气候、经济与历史，分成若干自然段。' +
  '只输出纯文本正文，不要使用任何 Markdown 标记（不要标题符号、列表符号、加粗、代码块），' +
  '也不要调用任何工具，直接给出正文。'

// 第 5 场要 5 场同时在跑，切回时才有「该实例仍有活 run」这一支可断言：
// 正文再长一点，每场跑得久一点（5 场并发下模型还会更慢，只会让这一支更稳）。
const SCENARIO5_PROMPT =
  '请写一篇约 5000 字的说明文，介绍长江三角洲的地理、气候、经济与历史，分成若干自然段。' +
  '只输出纯文本正文，不要使用任何 Markdown 标记（不要标题符号、列表符号、加粗、代码块），' +
  '也不要调用任何工具，直接给出正文。'

// ── 场次 1：金路径 ──────────────────────────────────────────────────────────
async function scenario1(ctx) {
  const { page, tracker } = ctx
  await login(page)
  await send(page, `【S1】${LONG_PROMPT}`)

  const run = await waitFor('POST /api/runs 返回 runId/sessionId', () => tracker.runs[0] || null, 120000)
  const st = await waitFor(
    `出现 GET /api/runs/${run.runId}/stream 请求`,
    () => tracker.streams.find((s) => s.runId === run.runId) || null,
    120000,
  )
  pass(`场景1：出现 GET /api/runs/${run.runId}/stream 请求`)
  await waitFor('流响应头到达', () => (st.contentType !== null ? true : null), 60000)
  eq(
    '场景1：流响应头 content-type 是 text/event-stream',
    'text/event-stream',
    (st.contentType || '').split(';')[0].trim(),
  )

  // 收口前逐字到达：气泡文本至少被观察到两次不同长度。
  const lengths = new Set()
  let sawStreaming = false
  let settled = false
  const deadline = Date.now() + TIMEOUT_MS
  while (Date.now() < deadline) {
    const b = await lastAssistantBubble(page)
    if (b.state === 'streaming') {
      sawStreaming = true
      if (b.text) lengths.add(b.text.length)
    } else if (b.state === 'done') {
      settled = true
      break
    }
    await sleep(120)
  }
  truthy('场景1：收口前气泡处于 streaming 态', sawStreaming)
  truthy(
    `场景1：收口前气泡文本至少被观察到两次不同长度（实测 ${lengths.size} 种长度：${[...lengths]
      .slice(0, 8)
      .join('/')}）`,
    lengths.size >= 2,
    `只观察到 ${lengths.size} 种`,
  )
  truthy('场景1：气泡最终收口（state=done）', settled)

  eq('场景1：全程零 GET /api/runs/*/frames 请求', 0, tracker.frames.length)

  await assertPageEqualsLog(page, '场景1', run.sessionId, run.runId)
  await page.screenshot({ path: `${evidenceDir}/s1-gold-path.png` })
}

// ── 场次 2：刷新重建 ────────────────────────────────────────────────────────
async function scenario2(ctx) {
  const { page, tracker } = ctx
  await login(page)
  await send(page, `【S2】${LONG_PROMPT}`)

  const run = await waitFor('POST /api/runs 返回 runId/sessionId', () => tracker.runs[0] || null, 120000)
  const partial = await waitFor(
    '气泡出现半截正文（run 仍在跑）',
    async () => {
      const b = await lastAssistantBubble(page)
      return b.state === 'streaming' && b.text.length > 0 ? b : null
    },
    120000,
  )
  pass(`场景2：刷新前气泡已有半截正文（${partial.text.length} 字）`)

  const streamsBefore = tracker.streams.length
  await page.reload({ waitUntil: 'domcontentloaded', timeout: 180000 })

  const after = await waitFor(
    '刷新后半截气泡重新出现',
    async () => {
      const b = await lastAssistantBubble(page)
      return b.text.length > 0 ? b : null
    },
    120000,
  )
  truthy(`场景2：刷新后半截气泡重新出现（${after.text.length} 字）`, after.text.length > 0)

  const newStream = await waitFor(
    '刷新后出现新的 GET /api/runs/<id>/stream 请求',
    () => (tracker.streams.length > streamsBefore ? tracker.streams[streamsBefore] : null),
    120000,
  )
  eq('场景2：刷新后的新流指向同一场 run', run.runId, newStream.runId)

  await waitFor(
    '刷新后收口（state=done）',
    async () => ((await lastAssistantBubble(page)).state === 'done' ? true : null),
    TIMEOUT_MS,
  )
  const cmp = await assertPageEqualsLog(page, '场景2', run.sessionId, run.runId)
  if (cmp) {
    truthy(
      `场景2：刷新后的半截正文长度不超过最终定稿长度（${after.text.length} ≤ ${cmp.pageText.length}）`,
      after.text.length <= cmp.pageText.length,
    )
  }
  await page.screenshot({ path: `${evidenceDir}/s2-reload.png` })
}

// ── 场次 3：断网恢复 ────────────────────────────────────────────────────────
/**
 * 断网这一场为什么还要动 Vite（实测结论，不是猜测）：
 *   - `context.setOffline(true)` 让**新**请求全失败（ERR_INTERNET_DISCONNECTED），
 *     但 **Chromium 不拆已经建立的连接**——实测断网后 SSE 照样在推帧、气泡一直 streaming。
 *   - 所以要让前端「看见断流」，必须断**浏览器这一侧的连接**：把 Vite（浏览器唯一的对端）停掉。
 *     setOffline(true/false) 仍然按要求用来制造「新请求失败 / 新请求恢复」。
 *   - Vite 回来时必须用**不起 WS 服务**的那一份配置：默认配置带 WS，客户端的
 *     `new WebSocket(socketUrl, "vite-ping")` 每 1 秒探一次、探通就 location.reload()
 *     （web/node_modules/vite/dist/client/client.mjs:865-870、1003-1048）——
 *     那样量到的是重载后的 activate 路径（会话恢复 → watchRun → reattach），不是页内 reattach。
 *     不起 WS → ping 永远探不通 → 页面不重载。本场断言主框架导航 0 次来钉住这件事。
 *   - 这台「不起 WS」的 Vite 一直用到收尾，不换回带 WS 的那一台（免得污染后面的场次）。
 */
async function stopViteForReal(label) {
  const pid = (readFileSync(vitePidFile, 'utf8').trim() || '').split(/\s+/)[0]
  truthy(`${label}：pid 文件里有 Vite PID（${pid}）`, !!pid)
  const cmdline = pid ? execFileSync('ps', ['-p', pid, '-o', 'command='], { encoding: 'utf8' }).trim() : ''
  if (!cmdline.includes('vite')) {
    throw new Error(`pid ${pid} 的命令行不含 vite，不是本脚本的 Vite，拒绝 kill`)
  }
  process.kill(Number(pid), 'SIGKILL')
  await waitFor(
    `${label}：Vite 端口真的空了`,
    async () => {
      const res = await fetch(`${webBase}/`, { method: 'GET' }).catch(() => null)
      return !res ? true : null
    },
    30000,
    300,
  )
  pass(`${label}：已停掉 Vite（PID ${pid}），浏览器这一侧的连接真的断了`)
}

async function startViteAgain(label, nows = false) {
  // 幂等：已经在跑就别再起一份——再起一份会因为端口被占而秒退，
  // 还会把 pid 文件写成那个死进程的 PID，收尾就停不掉真正在跑的那个了。
  const alive = await fetch(`${webBase}/`, { method: 'GET' })
    .then((r) => r.status === 200)
    .catch(() => false)
  if (alive) {
    pass(`${label}：Vite 本来就在跑，不重复起`)
    return
  }
  // nows = 用「不起 WS 服务」的那份配置重启：默认配置带 WS，Vite 一回来客户端的
  // ping 探通就整页 reload()，量到的会是重载后的 activate 路径，不是页内 reattach。
  execSync(nows ? viteRestartNowsCmd : viteRestartCmd, { stdio: 'ignore' })
  await waitFor(
    `${label}：Vite 重启就绪（${webBase}/ = 200）`,
    async () => {
      const res = await fetch(`${webBase}/`, { method: 'GET' }).catch(() => null)
      return res && res.status === 200 ? true : null
    },
    120000,
    300,
  )
  pass(`${label}：Vite 已重启${nows ? '（不起 WS 服务，页面不会整页重载）' : ''}`)
}

async function scenario3(ctx) {
  const { page, tracker, context } = ctx
  await login(page)
  const navBase = tracker.navigations()
  await send(page, `【S3】${LONG_PROMPT}`)

  const run = await waitFor('POST /api/runs 返回 runId/sessionId', () => tracker.runs[0] || null, 120000)
  await waitFor(
    '气泡出现半截正文（run 仍在跑）',
    async () => {
      const b = await lastAssistantBubble(page)
      return b.state === 'streaming' && b.text.length > 0 ? b : null
    },
    120000,
  )
  let beforeLen = 0
  {
    const b = await lastAssistantBubble(page)
    beforeLen = b.text.length
  }

  await context.setOffline(true)
  pass('场景3：已 setOffline(true)（新请求开始失败）')

  // 已建立的连接不会因 offline 模拟而断 → 把浏览器这一侧的对端停掉，让断流真的发生。
  await stopViteForReal('场景3')

  await waitFor(
    '断流后出现离线提示「拉不到帧，改看会话状态」',
    async () => ((await page.locator(SEL.offlineNote).count()) > 0 ? true : null),
    60000,
    150,
  )
  pass('场景3：断流后出现离线提示「拉不到帧，改看会话状态」')

  // 关键：Vite 回来时用**不起 WS 服务**的那一份 —— 默认配置带 WS，客户端 ping 一探通
  // 就整页 reload()，量到的会是重载后的 activate 路径，不是页内 reattach。
  // 这台「不起 WS」的 Vite 一直用到收尾（不换回带 WS 的那一台，免得污染后面的场次）。
  await startViteAgain('场景3', true)

  const onlineAt = Date.now()
  await context.setOffline(false)

  const newStream = await waitFor(
    '恢复网络后 5 秒内出现一条成功的 /stream 请求（HTTP 200）',
    () => tracker.streams.find((s) => s.startedAt >= onlineAt && s.status === 200) || null,
    5000,
    100,
  )
  pass(`场景3：恢复网络后 ${Date.now() - onlineAt}ms 内重新接管（新的 /stream 请求，HTTP 200）`)

  await waitFor(
    '重新接管后文本继续增长',
    async () => {
      const b = await lastAssistantBubble(page)
      return b.text.length > beforeLen ? true : null
    },
    90000,
    150,
  )
  pass(`场景3：文本继续增长（断网前 ${beforeLen} 字 → 之后更长）`)

  await waitFor(
    '收口（state=done）',
    async () => ((await lastAssistantBubble(page)).state === 'done' ? true : null),
    TIMEOUT_MS,
  )
  await assertPageEqualsLog(page, '场景3', run.sessionId, run.runId)

  // 本场期间主框架一次都不许导航：断流与恢复都发生在页内。
  const navs = tracker.navigations() - navBase
  truthy(
    `场景3：本场主框架导航 0 次（实测 ${navs} 次；断流与恢复都在页内，没有整页重载）`,
    navs === 0,
    `实测导航 ${navs} 次`,
  )
  await page.screenshot({ path: `${evidenceDir}/s3-offline-recovery.png` })
}

// ── 场次 4：kill -9 → 租约过期 → 「继续这一轮」 ─────────────────────────────
async function startEngineAgain(label) {
  // 幂等：已经在跑就别再起一份（见 startViteAgain 的理由）。
  const alive = await fetch(`${engineBase}/api/auth/me`)
    .then((r) => r.status === 401)
    .catch(() => false)
  if (alive) {
    pass(`${label}：隔离引擎本来就在跑，不重复起`)
    return
  }
  execSync(engineRestartCmd, { stdio: 'ignore' })
  await waitFor(
    `${label}：隔离引擎重启就绪（/api/auth/me = 401）`,
    async () => {
      const res = await fetch(`${engineBase}/api/auth/me`).catch(() => null)
      return res && res.status === 401 ? true : null
    },
    120000,
    500,
  )
  pass(`${label}：隔离引擎已重启`)
}

async function scenario4(ctx) {
  const { page, tracker } = ctx
  await login(page)
  const navBase = tracker.navigations()
  await send(page, `【S4】${LONG_PROMPT}`)

  const run = await waitFor('POST /api/runs 返回 runId/sessionId', () => tracker.runs[0] || null, 120000)
  await waitFor(
    '气泡出现半截正文（run 仍在跑）',
    async () => {
      const b = await lastAssistantBubble(page)
      return b.state === 'streaming' && b.text.length > 0 ? b : null
    },
    120000,
  )

  try {
    // kill 只打脚本自己起的 PID：命令行里必须有 "-engine <host>:<port>" 这一段 ASCII。
    const pid = (readFileSync(enginePidFile, 'utf8').trim() || '').split(/\s+/)[0]
    truthy(`场景4：pid 文件里有引擎 PID（${pid}）`, !!pid)
    const cmdline = pid ? execFileSync('ps', ['-p', pid, '-o', 'command='], { encoding: 'utf8' }).trim() : ''
    if (!cmdline.includes(engineCmdlineTag)) {
      throw new Error(`pid ${pid} 的命令行不含 "${engineCmdlineTag}"，不是本脚本的引擎，拒绝 kill`)
    }
    process.kill(Number(pid), 'SIGKILL')
    pass(`场景4：已 kill -9 隔离引擎（PID ${pid}，命令行含 "${engineCmdlineTag}"）`)

    // 本场**不停 Vite**（施工包 §11.3 只写杀引擎）。引擎一死，会话状态查询就连不上；
    // run 流的 EventSource 多半半开着、一个 error 都不来（实测 kill -9 后 30 秒内无 error），
    // 所以离线提示来自「连着两拍状态查询连不上、且这两拍没有帧到过」（实测约 4 秒后出现），正文停住不再长。
    await waitFor(
      '杀掉引擎后出现离线提示「拉不到帧，改看会话状态」',
      async () => ((await page.locator(SEL.offlineNote).count()) > 0 ? true : null),
      60000,
      150,
    )
    pass('场景4：杀掉引擎后出现离线提示「拉不到帧，改看会话状态」')

    // 等租约过期（引擎 lease TTL 30s，TAKO_LEASE_WAIT 默认 35s）：过期后 run 才被判死。
    console.log(`   等租约过期 ${leaseWaitSec}s…`)
    await sleep(LEASE_WAIT_MS)

    await startEngineAgain('场景4')

    await waitFor(
      '租约过期后出现「继续这一轮」按钮',
      async () => ((await page.locator(SEL.resumeBtn).count()) > 0 ? true : null),
      120000,
      250,
    )
    const b4 = await lastAssistantBubble(page)
    const dom4 = await dumpBubbleDom(page)
    if (b4.state !== 'interrupted') {
      fail(
        `场景4：气泡状态是 interrupted（不是一直转圈）: 期望 [interrupted] 实际 [${b4.state}]；` +
          `气泡面诊断 ${JSON.stringify(dom4)}`,
      )
    } else {
      pass('场景4：气泡状态是 interrupted（不是一直转圈）')
    }
    const btnText = (await page.locator(SEL.resumeBtn).first().innerText()).trim()
    truthy('场景4：出现「继续这一轮」按钮', btnText.includes('继续'), `按钮文案 [${btnText}]`)
    await page.screenshot({ path: `${evidenceDir}/s4-interrupted.png` })

    const streamsBefore = tracker.streams.length
    await page.locator(SEL.resumeBtn).first().click()

    await waitFor(
      '点「继续这一轮」后出现新的 /stream 请求',
      () => (tracker.streams.length > streamsBefore ? tracker.streams[streamsBefore] : null),
      60000,
      150,
    )
    pass('场景4：点「继续这一轮」后出现新的 /stream 请求（续跑接回帧面）')

    await waitFor(
      '续跑后收口（state=done）',
      async () => ((await lastAssistantBubble(page)).state === 'done' ? true : null),
      TIMEOUT_MS,
    )
    await assertPageEqualsLog(page, '场景4', run.sessionId, run.runId)
    await page.screenshot({ path: `${evidenceDir}/s4-resumed.png` })

    // 本场期间主框架一次都不许导航：断流与接管都发生在页内（没停 Vite，不该有重载）。
    const navs = tracker.navigations() - navBase
    truthy(
      `场景4：本场主框架导航 0 次（实测 ${navs} 次；断流与接管都在页内，没有整页重载）`,
      navs === 0,
      `实测导航 ${navs} 次`,
    )
  } finally {
    // 下一场要用得着引擎与 Vite：不管本场成败，都把它们起回来。
    await startEngineAgain('场景4（收尾）').catch(() => {})
    await startViteAgain('场景4（收尾）', true).catch(() => {})
  }
}

// ── 场次 5：单标签页并发连接 ────────────────────────────────────────────────
/** 一组区间（[开始, 结束]）的最大重叠数。 */
function maxOverlap(intervals) {
  const events = []
  for (const iv of intervals) {
    events.push({ t: iv.start, d: 1 })
    events.push({ t: iv.end, d: -1 })
  }
  // 同一时刻先算「结束」再算「开始」：区间是半开 [start, end)。
  events.sort((a, b) => (a.t === b.t ? a.d - b.d : a.t - b.t))
  let cur = 0
  let max = 0
  for (const e of events) {
    cur += e.d
    if (cur > max) max = cur
  }
  return max
}

async function scenario5(ctx) {
  const { page, tracker } = ctx
  await login(page)

  const sessions = []
  for (let i = 1; i <= 5; i++) {
    if (i > 1) {
      await page.getByRole('button', { name: '新对话', exact: true }).click()
      await page.locator(SEL.composer).waitFor({ timeout: 30000 })
    }
    const before = tracker.runs.length
    await send(page, `【S${i}】${SCENARIO5_PROMPT}`)
    const run = await waitFor(
      `第 ${i} 场：POST /api/runs 返回 runId/sessionId`,
      () => (tracker.runs.length > before ? tracker.runs[tracker.runs.length - 1] : null),
      120000,
    )
    sessions.push({ i, marker: `【S${i}】`, runId: run.runId, sessionId: run.sessionId })
    console.log(`   第 ${i} 场已投：run=${run.runId} session=${run.sessionId}`)
  }
  truthy('场景5：同一标签页开了 5 个会话，各投了一条长回答', sessions.length === 5)

  // —— 并发口径 ——
  // 权威口径是**应用自己的 EventSource 账**：前端切走时先 close 旧流、再 open 新流，
  // 这本账记的就是「同时在飞几条 run 流」。浏览器侧的请求结束事件对 SSE 不可靠
  // （实测 requestfinished 会在流还开着时就报），所以只用它做旁证与解释。
  const esLog = await page.evaluate(() => (window.__esLog || []).map((r) => ({ ...r })))
  const runStreamRecs = esLog.filter((r) => /\/api\/runs\/[^/?]+\/stream/.test(r.url))
  const esNow = Date.now()
  const esIntervals = runStreamRecs.map((r) => ({ start: r.openedAt, end: r.closedAt ?? esNow }))
  const esMax = maxOverlap(esIntervals)
  truthy(
    `场景5：应用侧同时在飞的 run 流 ≤ 1（EventSource 账实测峰值 ${esMax}，共开过 ${runStreamRecs.length} 条）`,
    esMax <= 1,
    `峰值 ${esMax}`,
  )

  // 旁证：浏览器确实发起了同样多的 /stream 请求，且一场对一场（runId 对得上）。
  const esRunIds = runStreamRecs.map((r) => (r.url.match(/\/api\/runs\/([^/?]+)\/stream/) || [])[1] || '')
  const reqRunIds = tracker.streams.map((s) => s.runId)
  truthy(
    `场景5：浏览器侧发起的 /stream 请求数与 EventSource 账一致（${reqRunIds.length} vs ${esRunIds.length}）`,
    reqRunIds.length === esRunIds.length,
  )
  truthy(
    '场景5：浏览器侧 /stream 请求与 EventSource 账的 runId 逐一对应',
    reqRunIds.every((id, i) => esRunIds[i] === id),
    `浏览器 [${reqRunIds.join(',')}] vs 账 [${esRunIds.join(',')}]`,
  )

  // 浏览器请求区间若有重叠：只要应用侧账显示没有真并流，就按「结束事件通知晚于开始事件」解释，
  // 不误判成真并流；应用侧真有重叠则前面那条断言已经判红。
  const reqIntervals = tracker.streams.map((s) => ({ start: s.startedAt, end: s.endedAt ?? esNow }))
  const reqMax = maxOverlap(reqIntervals)
  if (reqMax > 1) {
    truthy(
      `场景5：浏览器请求区间峰值 ${reqMax} > 1，但应用侧 EventSource 账峰值 ${esMax} ≤ 1 —— 是结束事件通知晚于开始事件，不是真并流`,
      esMax <= 1,
    )
  } else {
    truthy(`场景5：浏览器请求区间峰值 ${reqMax} ≤ 1（与应用侧 EventSource 账一致）`, reqMax <= 1)
  }

  // —— 期间 GET /api/sessions/<sid> 持续有响应 ——
  // 状态查询由前端的 2 秒一拍状态定时器发起：5 场投完可能还没到第一拍，
  // 所以先等第一拍出现（有上限），再断言这一拍起全部 200。
  await waitFor(
    '出现 GET /api/sessions/<sid> 状态查询',
    () => (tracker.sessionGets.length > 0 ? true : null),
    30000,
    200,
  )
  const badSessionGets = tracker.sessionGets.filter((s) => s.status !== 200)
  truthy(
    `场景5：期间 GET /api/sessions/<sid> 请求全部 200（共 ${tracker.sessionGets.length} 次，异常 ${
      badSessionGets.length
    } 次）`,
    badSessionGets.length === 0,
    `异常：${badSessionGets.map((s) => `${s.url} → ${s.status}`).join(', ')}`,
  )

  // —— 逐个切回：按「该实例此刻是否仍有活 run」分别断言 ——
  const switchReport = []
  for (const s of sessions) {
    const state = await sessionState(s.sessionId)
    const stillLive = !!state.liveRunId
    const before = tracker.streams.length
    await page.locator(SEL.recentItem).filter({ hasText: s.marker }).first().click()
    await page.locator(SEL.assistantText).first().waitFor({ timeout: 60000 })
    if (stillLive) {
      const rec = await waitFor(
        `切回第 ${s.i} 场（仍有活 run）出现新的 /stream 请求`,
        () => (tracker.streams.length > before ? tracker.streams[tracker.streams.length - 1] : null),
        60000,
        150,
      )
      eq(`场景5：切回第 ${s.i} 场的新流指向这场 run`, s.runId, rec.runId)
      const b = await lastAssistantBubble(page)
      truthy(`场景5：切回第 ${s.i} 场（仍有活 run）重建出正文`, b.text.length > 0)
      switchReport.push(`第 ${s.i} 场：仍有活 run → 新开一条流并重建`)
    } else {
      await sleep(1500)
      const opened = tracker.streams.length > before
      truthy(
        `场景5：切回第 ${s.i} 场（已收口）不再开新流`,
        !opened,
        `多开了 ${tracker.streams.length - before} 条`,
      )
      const b = await lastAssistantBubble(page)
      truthy(`场景5：切回第 ${s.i} 场（已收口）直接展示定稿`, b.text.length > 0)
      switchReport.push(`第 ${s.i} 场：已收口 → 直接展示定稿、不再开流`)
    }
    await page.screenshot({ path: `${evidenceDir}/s5-session-${s.i}.png` })
  }
  writeFileSync(`${evidenceDir}/s5-switch-report.txt`, switchReport.join('\n') + '\n', 'utf8')

  // —— 5 场全部收口 ——
  const settled = []
  for (const s of sessions) {
    const st = await waitFor(
      `第 ${s.i} 场收口（liveRunId 变空）`,
      async () => {
        const state = await sessionState(s.sessionId)
        return !state.liveRunId ? state : null
      },
      TIMEOUT_MS,
      1000,
    )
    settled.push(st)
  }
  truthy('场景5：5 场全部收口', settled.length === 5)

  // API 说 5 场都收口了，但**页面的观察者**每 2 秒才核一次会话状态：它可能还没注意到
  // 「这场 run 结束了」。这时切回那一场，页面会重新挂一条流（服务端把已结束的 run 重放一遍、
  // 页面再按 log 收口），「切回已收口的会话不再开新流」这条断言就会偶发红——与产品行为无关，
  // 是断言在替观察者做时序假设。
  // 等法：等每场会话的 log 都被页面拉过一次（观察者收口时必拉 log 对账），等到了再切。
  // 有上限；等不到也不新增失败——下面的断言照旧会说话。
  const settledAt = Date.now()
  try {
    await waitFor(
      '页面侧观察者收口（5 场的 log 都拉过）',
      () =>
        sessions.every((s) =>
          tracker.logs.some((l) => l.sessionId === s.sessionId && l.at >= settledAt - 3000),
        )
          ? true
          : null,
      15000,
      300,
    )
  } catch {
    /* 等不到就让下面的断言自己判红 */
  }

  // —— 收口后再逐个切回：应直接展示定稿、不再开流 ——
  for (const s of sessions) {
    const before = tracker.streams.length
    await page.locator(SEL.recentItem).filter({ hasText: s.marker }).first().click()
    await page.locator(SEL.assistantText).first().waitFor({ timeout: 60000 })
    await sleep(1200)
    const opened = tracker.streams.length > before
    truthy(
      `场景5：全部收口后切回第 ${s.i} 场不再开新流`,
      !opened,
      `多开了 ${tracker.streams.length - before} 条：${tracker.streams
        .slice(before)
        .map((x) => x.runId)
        .join(',')}`,
    )
    await assertPageEqualsLog(page, `场景5 第 ${s.i} 场`, s.sessionId, s.runId)
  }

  // —— 收尾再核一次会话状态查询：期间一直在打，且全部 200 ——
  const badLater = tracker.sessionGets.filter((s) => s.status !== 200)
  truthy(
    `场景5：全程 GET /api/sessions/<sid> 请求全部 200（共 ${tracker.sessionGets.length} 次，异常 ${
      badLater.length
    } 次）`,
    badLater.length === 0 && tracker.sessionGets.length > badSessionGets.length + 1,
    `异常：${badLater.map((s) => `${s.url} → ${s.status}`).join(', ')}`,
  )
}

// ── 场次编排 ────────────────────────────────────────────────────────────────
const SCENARIOS = [
  { no: 1, name: '金路径', run: scenario1 },
  { no: 2, name: '刷新重建', run: scenario2 },
  { no: 3, name: '断网恢复', run: scenario3 },
  { no: 4, name: 'kill -9 后接管', run: scenario4 },
  { no: 5, name: '单标签页并发连接', run: scenario5 },
]

const browser = await chromium.launch({ headless: true })
const scenarioErrors = []
try {
  for (const sc of SCENARIOS) {
    console.log(`=== 场景 ${sc.no}：${sc.name} ===`)
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    await context.addInitScript(ES_PATCH)
    const page = await context.newPage()
    const tracker = createTracker(page)
    const ctx = { page, tracker, context, browser }
    try {
      await sc.run(ctx)
    } catch (e) {
      failed += 1
      const msg = `场景${sc.no} ${sc.name}：${e?.message ?? e}`
      failures.push(msg)
      scenarioErrors.push(msg)
      console.log(`FAIL ${msg}`)
      try {
        await page.screenshot({ path: `${evidenceDir}/s${sc.no}-failure.png` })
      } catch {
        /* 截图失败不影响判定 */
      }
    } finally {
      await context.close().catch(() => {})
    }
  }
} finally {
  await browser.close()
}

console.log('')
console.log(`通过 ${passed} 条，失败 ${failed} 条`)
console.log(`RUN_STREAM_UI_RESULT passed=${passed} failed=${failed}`)
if (failed > 0) {
  console.log('失败明细：')
  for (const f of failures) console.log(`  - ${f}`)
  process.exit(1)
}
process.exit(0)
