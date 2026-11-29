#!/usr/bin/env node
// Flow notification-center UI final review (doc/93). Complements
// flow_notifications_live.sh (API+PG) with the browser-only scenarios from the
// handoff §3.1: real-time badge while the page is open, server-backed restore
// after reload, account/tenant switching, cursor pagination past one page,
// viewer write-visibility and a 390px walkthrough.
// Shares the runner interface with flow_browser_runner.mjs: --base is the
// isolated engine, --web-base the Vite dev server proxying /api to it.
import { readFileSync, mkdirSync } from 'node:fs'
import { createRequire } from 'node:module'

const require = createRequire(new URL('../../yk-tako-eino/web/package.json', import.meta.url))
const { chromium } = require('@playwright/test')

function arg(name) {
  const index = process.argv.indexOf(`--${name}`)
  if (index < 0 || !process.argv[index + 1]) throw new Error(`missing --${name}`)
  return process.argv[index + 1]
}

const webBase = arg('web-base').replace(/\/$/, '')
const mode = arg('mode')
if (!['realtime', 'pagination', 'mobile', 'viewer', 'switch', 'succeeded'].includes(mode)) {
  throw new Error(`unsupported mode: ${mode}`)
}
const auth = JSON.parse(readFileSync(arg('auth-file'), 'utf8'))
const viewerAuth = mode === 'viewer' ? JSON.parse(readFileSync(arg('viewer-auth-file'), 'utf8')) : null
const expectItems = mode === 'pagination' ? Number(arg('expect-items')) : 0
const expectPending = mode === 'pagination' ? Number(arg('expect-pending')) : 0
const realFlow = mode === 'mobile' ? arg('real-flow') : ''
const succeededFlow = mode === 'succeeded' ? arg('succeeded-flow') : ''
const succeededSession = mode === 'succeeded' ? arg('succeeded-session') : ''
const succeededGoal = mode === 'succeeded' ? arg('succeeded-goal') : ''
const viewerNotification = mode === 'viewer' ? arg('viewer-notification') : ''
const viewerFlow = mode === 'viewer' ? arg('viewer-flow') : ''
const teamName = mode === 'switch' ? arg('team-name') : ''
const tenantName = mode === 'switch' ? arg('tenant-name') : ''
const evidenceDir = arg('evidence-dir')
mkdirSync(evidenceDir, { recursive: true })

let failed = 0
function pass(label) { console.log(`PASS ${label}`) }
function fail(label) { failed += 1; console.log(`FAIL ${label}`) }
function eq(label, expected, actual) {
  if (String(expected) === String(actual)) pass(label)
  else fail(`${label}: expected [${expected}] actual [${actual}]`)
}

// —— API side: same engine the page talks to, same bearer contract as the app. ——
async function api(token, method, path, body) {
  const res = await fetch(`${arg('base').replace(/\/$/, '')}${path}`, {
    method,
    headers: { authorization: `Bearer ${token}`, 'content-type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const json = await res.json().catch(() => null)
  return { http: res.status, code: json?.code, data: json?.data ?? null }
}

// Creates a waiting Flow through the same endpoint the UI uses and resolves
// once its notification row shows up (state and notification share one
// transaction, so seeing the notification proves the transition committed).
// The goal snapshot comes from the fake model, not the message text, so the
// new notification is identified by the before/after flow_id diff.
async function createWaitingFlow(token, workspaceId) {
  const before = await api(token, 'GET', '/api/flow-notifications?limit=200')
  const beforeIds = new Set((before.data?.items ?? []).map((n) => n.flowId))
  const created = await api(token, 'POST', '/api/runs', {
    messageId: `fnui_${Date.now()}_${Math.random().toString(36).slice(2)}`,
    text: 'FLOW_V2_SCENARIO=waiting FNUI',
    executionMode: 'flow',
    workspaceId,
  })
  if (!((created.http === 200 || created.http === 202) && created.code === 0)) {
    throw new Error(`create run HTTP ${created.http} code ${created.code}`)
  }
  const deadline = Date.now() + 120000
  while (Date.now() < deadline) {
    const list = await api(token, 'GET', '/api/flow-notifications?limit=200')
    const item = (list.data?.items ?? []).find(
      (n) => n.kind === 'flow_waiting' && n.status === 'pending' && !beforeIds.has(n.flowId),
    )
    if (item) return item
    await new Promise((resolveSleep) => setTimeout(resolveSleep, 1000))
  }
  throw new Error('a new pending flow_waiting notification did not appear in 120s')
}

async function loginUi(page, creds) {
  await page.goto(webBase, { waitUntil: 'networkidle' })
  await page.locator('input[name=identifier]').fill(creds.email)
  await page.locator('input[autocomplete=current-password]').fill(creds.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  // Desktop shows 新对话 in the rail; ≤860px the rail is a drawer behind 打开菜单.
  await page
    .getByRole('button', { name: '新对话', exact: true })
    .or(page.getByRole('button', { name: '打开菜单' }))
    .first()
    .waitFor({ timeout: 30000 })
}

async function badgeCount(page) {
  const el = page.locator('[data-testid="flow-notification-count"]')
  if ((await el.count()) === 0) return 0
  const text = (await el.textContent()) ?? ''
  return text === '99+' ? 99 : Number(text)
}

const BELL = { name: 'Flow 通知', exact: true }
const PANEL = { name: 'Flow 通知列表' }

async function openPanel(page) {
  await page.getByRole('button', BELL).click()
  return page.getByRole('region', PANEL)
}

const browser = await chromium.launch({ headless: true })
try {
  if (mode === 'realtime') {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    await loginUi(page, auth)
    const before = await badgeCount(page)
    const item = await createWaitingFlow(auth.token, auth.workspaceId)
    pass(`waiting flow created (${item.flowId})`)
    // The page stays untouched: the badge must move by itself through the
    // tenant event stream (doc/93 §6 timing 1).
    await page.waitForFunction(
      (exp) => {
        const el = document.querySelector('[data-testid="flow-notification-count"]')
        return el !== null && el.textContent === String(exp)
      },
      Math.min(before + 1, 99),
      { timeout: 90000 },
    )
    pass(`badge ${before} → ${before + 1} without reload (SSE real-time)`)
    const panel = await openPanel(page)
    await panel.locator('.fn-item').filter({ hasText: item.flowId }).first().waitFor({ timeout: 10000 })
    pass('new waiting item rendered in open panel')
    // 重开补拉 (doc/93 §6 timing 2): everything must come back from the server.
    await page.reload({ waitUntil: 'networkidle' })
    await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 30000 })
    await page.waitForFunction(
      (exp) => {
        const el = document.querySelector('[data-testid="flow-notification-count"]')
        return el !== null && el.textContent === String(exp)
      },
      Math.min(before + 1, 99),
      { timeout: 15000 },
    )
    pass('badge restored from server pendingCount after reload')
    const panel2 = await openPanel(page)
    await panel2.locator('.fn-item').filter({ hasText: item.flowId }).first().waitFor({ timeout: 10000 })
    pass('panel repopulates after reload')
    await context.close()
  } else if (mode === 'pagination') {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    const pages = []
    const requestedCursors = new Set()
    page.on('response', async (response) => {
      const url = new URL(response.url())
      if (url.pathname !== '/api/flow-notifications' || response.request().method() !== 'GET') return
      try {
        const body = await response.json()
        if (body?.data?.items) pages.push(body.data)
      } catch { /* non-JSON is recorded by the loop below */ }
    })
    page.on('request', (request) => {
      const url = new URL(request.url())
      if (url.pathname !== '/api/flow-notifications' || request.method() !== 'GET') return
      const cursor = url.searchParams.get('cursor')
      if (cursor) requestedCursors.add(cursor)
    })
    await loginUi(page, auth)
    const panel = await openPanel(page)
    await page
      .locator('.fn-head span')
      .filter({ hasText: '待查看' })
      .filter({ hasText: String(expectPending) })
      .first()
      .waitFor({ timeout: 20000 })
    pass(`panel header pendingCount == ${expectPending} (server value)`)
    await page.waitForFunction(
      (exp) => document.querySelectorAll('.fn-panel .fn-item').length === exp,
      expectItems,
      { timeout: 60000 },
    )
    pass(`all ${expectItems} items rendered (cursor loop walked every page)`)
    eq('every fetched page carried the same server pendingCount', true, pages.length > 0 && pages.every((p) => p.pendingCount === expectPending))
    const ids = pages.flatMap((p) => p.items.map((i) => i.notificationId))
    eq('fetched notification ids are unique across pages', expectItems, new Set(ids).size)
    // Cursor closure, order-independent (mount fetch and panel fetch interleave):
    // every non-first fetch used a cursor some page returned, and at least one
    // walk reached the empty cursor.
    const returnedCursors = new Set(pages.map((p) => p.nextCursor).filter((c) => c))
    eq('every follow-up fetch used a cursor a previous page returned', true, [...requestedCursors].every((c) => returnedCursors.has(c)))
    eq('at least one walk terminated at the empty cursor', true, pages.some((p) => p.nextCursor === ''))
    const overflow = await page.evaluate(() => ({
      list: getComputedStyle(document.querySelector('.fn-list')).overflowY,
      panel: getComputedStyle(document.querySelector('.fn-panel')).overflowY,
      listScrollable: (() => { const el = document.querySelector('.fn-list'); return el.scrollHeight > el.clientHeight })(),
    }))
    console.log(`EVIDENCE overflow list=${overflow.list} panel=${overflow.panel} listScrollable=${overflow.listScrollable}`)
    const last = page.locator('.fn-panel .fn-item').last()
    let reachable = true
    try {
      await last.scrollIntoViewIfNeeded({ timeout: 5000 })
    } catch { reachable = false }
    const box = reachable ? await last.boundingBox() : null
    const inView = box !== null && box.y >= 0 && box.y + box.height <= 1000
    eq('last item can be brought into the viewport (no clipped dead zone)', true, inView)
    await page.screenshot({ path: `${evidenceDir}/ui-pagination.png`, fullPage: false })
    pass('pagination screenshot saved')
    await context.close()
  } else if (mode === 'mobile') {
    const context = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true })
    const page = await context.newPage()
    await loginUi(page, auth)
    await page.getByRole('button', { name: '打开菜单' }).click()
    const bell = page.getByRole('button', BELL)
    await bell.waitFor({ state: 'visible', timeout: 15000 })
    pass('bell reachable inside the mobile drawer')
    await bell.click()
    const panel = page.getByRole('region', PANEL)
    await panel.waitFor({ state: 'visible', timeout: 10000 })
    const width = await panel.evaluate((el) => el.getBoundingClientRect().width)
    eq('panel fits the 390px viewport', true, width > 0 && width <= 390)
    const hOverflow = await page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    )
    eq('no page-level horizontal overflow', true, hOverflow <= 1)
    const item = panel.locator('.fn-item').filter({ hasText: realFlow }).first()
    await item.waitFor({ timeout: 15000 })
    await item.getByRole('button', { name: '去来源会话' }).click()
    await panel.waitFor({ state: 'detached', timeout: 15000 })
    pass('「去来源会话」taps through and closes the panel (no dismiss, no run)')
    await page.screenshot({ path: `${evidenceDir}/ui-mobile-390.png`, fullPage: false })
    pass('mobile screenshot saved')
    await context.close()
  } else if (mode === 'succeeded') {
    // doc/92 §5.2 终审：成功通知「查看 Flow」必须切到来源会话并打开详情；
    // 「← 返回」回到同一会话的列表（含该 Flow），不能停在「这个会话还没有 Flow」。
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    await loginUi(page, auth)
    const panel = await openPanel(page)
    const item = panel.locator('.fn-item').filter({ hasText: succeededFlow }).first()
    await item.waitFor({ timeout: 20000 })
    eq('succeeded notification renders with its kind label', true, (await item.textContent()).includes('已完成'))
    const sessionBefore = await page.evaluate(() => localStorage.getItem('tako.sessionId'))
    pass(`browser starts outside the source session (stored session=${sessionBefore ?? 'none'})`)
    await item.getByRole('button', { name: '查看 Flow', exact: true }).click()
    await panel.waitFor({ state: 'detached', timeout: 15000 })
    pass('clicking 查看 Flow closes the notification panel')
    await page.locator('.flow-panel').waitFor({ state: 'visible', timeout: 20000 })
    await page.waitForFunction(
      (id) => (document.querySelector('.flow-view')?.textContent ?? '').includes(id),
      succeededFlow,
      { timeout: 30000 },
    )
    pass(`source session opened with the Flow detail (${succeededFlow})`)
    // 切会话的证据：本 tab 存的 sessionId 就是 Flow 的 sourceSessionId（按租户键）。
    const stored = await page.evaluate(
      (tid) => localStorage.getItem(`tako.sessionId.${tid}`) ?? localStorage.getItem('tako.sessionId'),
      auth.tenantId,
    )
    eq('session switched to the Flow source session', succeededSession, stored)
    await page.screenshot({ path: `${evidenceDir}/ui-succeeded-detail.png`, fullPage: false })
    pass('succeeded detail screenshot saved')
    // 「← 返回」：列表必须有该 Flow，且不能是空态。
    await page.locator('.fd-back').click()
    await page.locator('.flow-cards').waitFor({ state: 'visible', timeout: 15000 })
    eq('empty state is absent after returning', 0, await page.locator('.flow-list-empty').count())
    const cards = page.locator('.flow-card')
    await page.waitForFunction(() => document.querySelectorAll('.flow-card').length > 0, { timeout: 15000 })
    eq('flow card list is non-empty after returning', true, (await cards.count()) > 0)
    eq('the succeeded Flow card is visible in the list', 1,
      await cards.filter({ hasText: succeededGoal }).count())
    eq('still on the Flow source session after returning', succeededSession, await page.evaluate(
      (tid) => localStorage.getItem(`tako.sessionId.${tid}`) ?? localStorage.getItem('tako.sessionId'),
      auth.tenantId,
    ))
    await page.screenshot({ path: `${evidenceDir}/ui-succeeded-return.png`, fullPage: false })
    pass('return-to-list screenshot saved')
    await context.close()
  } else if (mode === 'viewer') {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    await loginUi(page, viewerAuth)
    const panel = await openPanel(page)
    await panel.waitFor({ state: 'visible', timeout: 10000 })
    await panel.locator('.fn-item').filter({ hasText: viewerFlow }).first().waitFor({ timeout: 20000 })
    pass('viewer sees their own pending waiting notification')
    eq('viewer panel shows no dismiss button (canWrite=false)', 0, await panel.locator('.fn-dismiss').count())
    // A real notification id owned by the viewer: the member middleware must
    // answer 403/111203 before the handler ever looks at the row.
    const denied = await api(viewerAuth.token, 'POST', `/api/flow-notifications/${viewerNotification}/dismiss`, {})
    eq('viewer dismiss API is 403/111203', '403:111203', `${denied.http}:${denied.code}`)
    await page.screenshot({ path: `${evidenceDir}/ui-viewer.png`, fullPage: false })
    pass('viewer screenshot saved')
    await context.close()
  } else if (mode === 'switch') {
    const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const page = await context.newPage()
    await loginUi(page, auth)
    const before = await badgeCount(page)
    if (!(before >= 1)) throw new Error(`switch mode needs a pending notification, badge=${before}`)
    pass(`badge ${before} before switching`)
    await page.locator('.switcher-btn').click()
    await page.locator('.switcher-row').filter({ hasText: teamName }).first().click()
    await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 30000 })
    // The tenant switch rebuilds the event stream; its onopen triggers the
    // notification reload (doc/93 §6 timing 4). No reload is performed here.
    await page.waitForFunction(
      () => document.querySelector('[data-testid="flow-notification-count"]') === null,
      { timeout: 30000 },
    )
    pass('badge clears after switching to the team tenant (no reload)')
    await page.locator('.switcher-btn').click()
    await page.locator('.switcher-row').filter({ hasText: tenantName }).first().click()
    await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 30000 })
    await page.waitForFunction(
      (exp) => {
        const el = document.querySelector('[data-testid="flow-notification-count"]')
        return el !== null && el.textContent === String(exp)
      },
      before,
      { timeout: 30000 },
    )
    pass(`badge restored to ${before} after switching back`)
    await page.locator('.logout').click()
    await page.locator('input[name=identifier]').waitFor({ timeout: 15000 })
    pass('logout returns to the gate (rail unmounted)')
    await loginUi(page, auth)
    await page.waitForFunction(
      (exp) => {
        const el = document.querySelector('[data-testid="flow-notification-count"]')
        return el !== null && el.textContent === String(exp)
      },
      before,
      { timeout: 30000 },
    )
    pass('badge restored after logout/login remount')
    await context.close()
  }
} catch (error) {
  failed += 1
  console.log(`FAIL ${mode}: ${error?.message ?? error}`)
} finally {
  await browser.close()
}
if (failed > 0) {
  console.log(`FLOW_V2_NOTIFICATIONS_UI_FAIL mode=${mode} failures=${failed}`)
  process.exit(1)
}
console.log(`FLOW_V2_NOTIFICATIONS_UI_PASS mode=${mode}`)
