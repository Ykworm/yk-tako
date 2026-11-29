import { test, expect, type Page } from '@playwright/test'
import type { MemoryDiagnosticItem } from '../src/api'
import { login } from './helpers'

const W = 'w_e2e_diag'
const S = 's_e2e_diag'
const path = `/diagnostics?workspaceId=${W}`
const envelope = (data: unknown) => JSON.stringify({ code: 0, message: '', data })

const memoryLabels = Array.from({ length: 25 }, (_, index) => index === 0 ? '最新记忆' : `第 ${index + 1} 条记忆`)
const memoryRows: MemoryDiagnosticItem[] = memoryLabels.map((content, index) => ({
  id: `mem_${index}`,
  layer: index % 2 ? 'recall' : 'resident',
  scope: index === 2 ? 'user' : 'workspace',
  state: 'active',
  workspace: index === 2 ? 'w_source' : W,
  content,
  quote: `${content}的引用`,
  source: 'extracted',
  sourceSessionId: 'ses_source',
  sourceRunId: 'run_source',
  sourceSeq: index + 1,
  supersededBy: null,
  conflictWith: null,
  validFrom: null,
  expiresAt: null,
  createdAt: new Date(Date.UTC(2026, 10, 29, 12 - index)).toISOString(),
  updatedAt: new Date(Date.UTC(2026, 10, 29, 12 - index)).toISOString(),
  leftActiveAt: null,
  removedAt: null,
}))
memoryRows.push({
  id: 'mem_history', layer: 'resident', scope: 'workspace', state: 'superseded',
  workspace: W, content: '已被替代的历史记忆', quote: '', source: 'extracted',
  sourceSessionId: '', sourceRunId: '', sourceSeq: 0,
  supersededBy: 'mem_0', conflictWith: null, validFrom: null, expiresAt: null,
  createdAt: new Date(Date.UTC(2026, 10, 29, 11)).toISOString(),
  updatedAt: new Date(Date.UTC(2026, 10, 29, 11)).toISOString(),
  leftActiveAt: new Date(Date.UTC(2026, 10, 29, 11, 30)).toISOString(), removedAt: null,
})

const dialogueLabels = ['最新', '第二新', '第三新', '中间', '第三旧', '第二旧', '最早']
const dialogueRows = dialogueLabels.map((label, index) => {
  const finished = new Date(Date.UTC(2026, 10, 29, 12 - index))
  const indexed = new Date(finished.getTime() + 3 * 60_000)
  return {
    runId: `r_${index}`,
    sessionId: S,
    passage: `${label}原文块`,
    runes: `${label}原文块`.length,
    truncated: false,
    indexedAt: indexed.toISOString(),
    finishedAt: finished.toISOString(),
  }
})

async function mockDiagnosticApi(page: Page, opts: { memoryMode?: 'ok' | 'markdown'; fileParseError?: boolean } = {}) {
  const memoryRequests: URL[] = []
  const chunkRequests: URL[] = []

  await page.route('**/api/dev/dialogue-retrieval/**', async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/project')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ workspaceId: url.searchParams.get('workspaceId') ?? W, name: 'E2E 诊断项目', containerDir: '/tmp/e2e/container', contentDir: '/tmp/e2e/container/content', runtimeDir: '/tmp/e2e/container/runtime', layoutReady: true, needsMigration: false }),
      })
    }
    if (url.pathname.endsWith('/status')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ mode: 'pg_search', pointer: null, lexical: null, vector: null, coverage: { pending: 0, running: 0, retry: 0, failed: 0, consumerLag: -1, oldestPendingAt: null } }),
      })
    }
    if (url.pathname.endsWith('/query')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ mode: 'pg_search', binding: 'stale', lexical: [], vector: [], merged: [] }),
      })
    }
    if (url.pathname.endsWith('/chunks')) {
      chunkRequests.push(url)
      const limit = Number(url.searchParams.get('limit') ?? 10)
      const offset = Number(url.searchParams.get('offset') ?? 0)
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ items: dialogueRows.slice(offset, offset + limit), total: dialogueRows.length }),
      })
    }
    return route.continue()
  })

  await page.route('**/api/dev/memory/items?*', async (route) => {
    const url = new URL(route.request().url())
    memoryRequests.push(url)
    if (opts.memoryMode === 'markdown') {
      return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ code: 118001, message: '当前记忆模式不提供这个观测口', data: null }) })
    }
    const limit = Number(url.searchParams.get('limit') ?? 10)
    const offset = Number(url.searchParams.get('offset') ?? 0)
    const filtered = memoryRows.filter((row) =>
      (url.searchParams.get('layer') === 'all' || row.layer === url.searchParams.get('layer'))
      && (url.searchParams.get('scope') === 'all' || row.scope === url.searchParams.get('scope'))
      && row.state === (url.searchParams.get('state') ?? 'active'),
    )
    return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ workspaceId: W, mode: 'pipeline', items: filtered.slice(offset, offset + limit), total: filtered.length }) })
  })

  await page.route('**/api/dev/memory-file?*', async (route) => {
    const url = new URL(route.request().url())
    const target = url.searchParams.get('target')
    if (target === 'workspace') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ target: 'workspace', fileName: 'MEMORY.md', content: '- 项目事实：验收夹具', usedRunes: 11, cap: 4000, entryCount: 1, usageKnown: !opts.fileParseError, parseError: opts.fileParseError ? '第 2 行格式读不懂' : '' }),
      })
    }
    return route.fulfill({
      status: 200,
      contentType: 'application/json',
      body: envelope({ target: 'user', fileName: 'USER.md', content: '- 用户偏好：浅色界面', usedRunes: 11, cap: 2200, entryCount: 1, usageKnown: true, parseError: '' }),
    })
  })

  await page.route('**/api/sessions?*', (route) => route.fulfill({
    status: 200,
    contentType: 'application/json',
    body: envelope({ sessions: [{ id: S, title: 'E2E 会话', visibility: 'private', owner: true, createdAt: '2026-11-29T08:00:00Z', workspaceId: W }] }),
  }))

  return { memoryRequests, chunkRequests }
}

function shellTabs(page: Page) {
  return page.getByRole('tablist', { name: '诊断视图' }).getByRole('tab')
}

test('合并页三页签、侧栏在场可收起、切页签保状态', async ({ page }) => {
  await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)

  await expect(shellTabs(page)).toHaveCount(3)
  await expect(shellTabs(page).nth(0)).toHaveAttribute('aria-selected', 'true')
  await expect(page.getByRole('tab', { name: 'PG 原文块' })).toHaveAttribute('aria-selected', 'true')
  await expect(page.locator('.hit-meta strong')).toHaveText(dialogueRows.map((row) => row.runId))

  // 侧栏恢复（doc/103）：项目树与新对话在场，收起机制复用主壳 railOpen。
  await expect(page.locator('.rail')).toBeVisible()
  await expect(page.locator('.tree-project').first()).toBeVisible()
  await expect(page.getByRole('button', { name: '新对话' })).toBeVisible()
  await page.getByRole('button', { name: '收起侧栏' }).click()
  await expect(page.locator('.rail')).toHaveClass(/collapsed/)
  await page.getByRole('button', { name: '展开侧栏' }).click()
  await expect(page.locator('.rail')).not.toHaveClass(/collapsed/)

  await shellTabs(page).nth(1).click()
  await expect(page).toHaveURL(/tab=memory/)
  await expect(page.locator('.memory-card')).toHaveCount(10)
  await shellTabs(page).nth(2).click()
  await expect(page).toHaveURL(/tab=files/)
  await expect(page.locator('.file-content')).toContainText('用户偏好：浅色界面')
  await shellTabs(page).nth(0).click()
  // KeepAlive：切回对话原文，旧查询结果还在，不重拉。
  await expect(page.locator('.hit-meta strong')).toHaveText(dialogueRows.map((row) => row.runId))
})

test('对话原文空查询按完成时间倒序分页，切会话清空旧结果', async ({ page }) => {
  const { chunkRequests } = await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)

  await expect(page.locator('.result-count')).toContainText('共 7 条，显示 1–7 条')
  await expect(page.getByRole('button', { name: '上一页' })).toBeDisabled()
  expect(chunkRequests).toHaveLength(1)
  expect(chunkRequests[0].searchParams.get('q')).toBeNull()

  await page.getByLabel('条数').selectOption('5')
  await expect(page.locator('.hit')).toHaveCount(0)
  await page.getByRole('button', { name: '刷新列表' }).click()
  await expect(page.locator('.hit-meta strong')).toHaveText(dialogueRows.slice(0, 5).map((row) => row.runId))
  await page.getByRole('button', { name: '下一页' }).click()
  await expect(page.locator('.hit-meta strong')).toHaveText(dialogueRows.slice(5).map((row) => row.runId))
  expect(chunkRequests.at(-1)?.searchParams.get('offset')).toBe('5')

  await page.locator('.query-panel').getByLabel('会话').selectOption(S)
  await expect(page.locator('.hit')).toHaveCount(0)
  await page.getByRole('button', { name: '刷新列表' }).click()
  await expect(page.locator('.hit-meta strong')).toHaveText(dialogueRows.slice(0, 5).map((row) => row.runId))
  const last = chunkRequests.at(-1)
  expect(last?.searchParams.get('offset')).toBeNull()
  expect(last?.searchParams.get('sessionId')).toBe(S)
})

test('Memory items 默认 active、筛选翻回第一页、稳定分页', async ({ page }) => {
  const { memoryRequests } = await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(1).click()

  await expect(page.locator('.memory-card')).toHaveCount(10)
  await expect(page.locator('.result-count')).toHaveText('共 25 条，显示 1–10 条')
  expect(memoryRequests[0].searchParams.get('workspaceId')).toBe(W)
  expect(memoryRequests[0].searchParams.get('state')).toBe('active')
  expect(memoryRequests[0].searchParams.get('offset')).toBe('0')

  await page.getByLabel('条数').selectOption('20')
  await expect(page.locator('.memory-card')).toHaveCount(20)
  await page.getByRole('button', { name: '下一页' }).click()
  await expect(page.locator('.memory-card')).toHaveCount(5)
  expect(memoryRequests.at(-1)?.searchParams.get('offset')).toBe('20')

  await page.getByLabel('层').selectOption('recall')
  await expect(page.locator('.memory-card')).toHaveCount(12)
  expect(memoryRequests.at(-1)?.searchParams.get('offset')).toBe('0')
  expect(memoryRequests.at(-1)?.searchParams.get('layer')).toBe('recall')

  await page.getByLabel('层').selectOption('all')
  await page.getByLabel('状态').selectOption('superseded')
  await expect(page.locator('.memory-card')).toHaveCount(1)
  await expect(page.locator('.memory-card')).toContainText('已被替代的历史记忆')
  expect(memoryRequests.at(-1)?.searchParams.get('state')).toBe('superseded')
})

test('Memory items 详情展示完整正文、引用和生命周期字段', async ({ page }) => {
  await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(1).click()
  await page.getByRole('button', { name: /最新记忆/ }).click()

  const dialog = page.getByRole('dialog', { name: '记忆条目' })
  await expect(dialog).toBeVisible()
  await expect(dialog.locator('.memory-content')).toHaveText('最新记忆')
  await expect(dialog.locator('.memory-quote')).toHaveText('最新记忆的引用')
  await expect(dialog).toContainText('sourceSessionId')
  await expect(dialog).toContainText('ses_source')
  await expect(dialog).toContainText('supersededBy')
  await expect(dialog).toContainText('leftActiveAt')
  await expect(dialog).toContainText('removedAt')
  await expect(dialog.getByRole('button', { name: '编辑' })).toHaveCount(0)
  await dialog.getByRole('button', { name: '关闭', exact: true }).click()
  await expect(dialog).not.toBeVisible()
})

test('markdown 模式 Memory items 显示不可用而不是空列表', async ({ page }) => {
  await mockDiagnosticApi(page, { memoryMode: 'markdown' })
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(1).click()

  await expect(page.getByRole('alert')).toContainText('当前为 markdown 记忆模式')
  await expect(page.locator('.memory-card')).toHaveCount(0)
  await expect(page.locator('.empty-state')).toHaveCount(0)
  await expect(page.locator('.status-toggle')).toHaveClass(/failed/)
})

test('记忆文件页签读 USER.md 与项目 MEMORY.md 原文和用量', async ({ page }) => {
  await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(2).click()

  await expect(page.locator('.file-content')).toContainText('用户偏好：浅色界面')
  await expect(page.locator('.usage')).toContainText('USER.md')
  await expect(page.locator('.usage')).toContainText('11 / 2200 字符 · 1 条')
  await page.getByRole('tab', { name: '项目 MEMORY.md' }).click()
  await expect(page.locator('.file-content')).toContainText('项目事实：验收夹具')
  await expect(page.locator('.usage')).toContainText('MEMORY.md')
})

test('记忆文件格式读不懂时显示解析失败且用量不报 0', async ({ page }) => {
  await mockDiagnosticApi(page, { fileParseError: true })
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(2).click()
  await page.getByRole('tab', { name: '项目 MEMORY.md' }).click()

  await expect(page.getByRole('alert')).toContainText('解析失败：第 2 行格式读不懂')
  await expect(page.locator('.usage')).toContainText('用量未知')
  await expect(page.locator('.usage')).not.toContainText('0 / 4000')
})

test('项目右键在同源新标签页打开合并诊断页并保持原聊天页状态', async ({ page, context }) => {
  // 新标签页的诊断接口走 context.route 挡板，避免真实引擎负载下项目路径加载竞态；
  // 登录与项目树仍打真实后端，入口机制（window.open + sessionStorage 继承）不被 mock。
  await context.route('**/api/dev/dialogue-retrieval/**', async (route) => {
    const url = new URL(route.request().url())
    const wid = url.searchParams.get('workspaceId') ?? ''
    if (url.pathname.endsWith('/project')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ workspaceId: wid, name: '入口验收项目', containerDir: `/tmp/e2e/${wid}`, contentDir: `/tmp/e2e/${wid}/content`, runtimeDir: `/tmp/e2e/${wid}/runtime`, layoutReady: true, needsMigration: false }) })
    }
    if (url.pathname.endsWith('/status')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ mode: 'pg_search', pointer: null, lexical: null, vector: null, coverage: { pending: 0, running: 0, retry: 0, failed: 0, consumerLag: -1, oldestPendingAt: null } }) })
    }
    if (url.pathname.endsWith('/chunks')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ items: [], total: 0 }) })
    }
    return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ mode: 'pg_search', binding: 'stale', lexical: [], vector: [], merged: [] }) })
  })
  await login(page)
  const recent = page.locator('.recent-item').first()
  if (await recent.count()) {
    await recent.click()
    await expect(recent).toHaveClass(/on/)
  }
  const project = page.locator('.tree-project').first()
  await expect(project).toBeVisible()
  await project.click()
  await page.locator('.rail-body').evaluate((el) => { el.scrollTop = 120 })
  const before = await page.evaluate(() => ({
    url: location.href,
    page: sessionStorage.getItem('tako.page'),
    active: document.querySelector('.recent-item.on')?.getAttribute('title') ?? '',
    expanded: document.querySelector('.tree-project')?.getAttribute('aria-expanded'),
    scroll: document.querySelector('.rail-body')?.scrollTop,
  }))

  await project.click({ button: 'right' })
  const popupPromise = context.waitForEvent('page')
  await page.getByRole('menuitem', { name: '项目诊断', exact: true }).click()
  const popup = await popupPromise
  await popup.waitForLoadState('domcontentloaded')
  await expect(shellTabs(popup)).toHaveCount(3)
  await expect(popup.locator('.rail')).toBeVisible()
  const popupWorkspaceId = new URL(popup.url()).searchParams.get('workspaceId') ?? ''
  await expect(popup.locator('.path-row code').first()).toContainText(popupWorkspaceId)
  expect(await popup.evaluate(() => window.opener !== null)).toBe(true)
  expect(await popup.evaluate(() => sessionStorage.getItem('tako.configure.token') !== null)).toBe(true)

  const url = new URL(popup.url())
  expect(url.pathname).toBe('/diagnostics')
  expect(url.searchParams.get('workspaceId')).toBeTruthy()

  await popup.setViewportSize({ width: 390, height: 844 })
  expect(await popup.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

  const after = await page.evaluate(() => ({
    url: location.href,
    page: sessionStorage.getItem('tako.page'),
    active: document.querySelector('.recent-item.on')?.getAttribute('title') ?? '',
    expanded: document.querySelector('.tree-project')?.getAttribute('aria-expanded'),
    scroll: document.querySelector('.rail-body')?.scrollTop,
  }))
  expect(after).toEqual(before)
  await popup.close()
})

test('诊断页内右键项目就地换项目，不再开新标签页', async ({ page, context }) => {
  const { memoryRequests } = await mockDiagnosticApi(page)
  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(1).click()
  await expect(page.locator('.memory-card')).toHaveCount(10)

  const project = page.locator('.tree-project').first()
  await expect(project).toBeVisible()
  await project.click({ button: 'right' })
  const pagesBefore = context.pages().length
  await page.getByRole('menuitem', { name: '项目诊断', exact: true }).click()
  expect(context.pages().length).toBe(pagesBefore)

  const url = new URL(page.url())
  const switched = url.searchParams.get('workspaceId') ?? ''
  expect(switched).toBeTruthy()
  expect(switched).not.toBe(W)
  await expect.poll(() => memoryRequests.at(-1)?.searchParams.get('workspaceId')).toBe(switched)
})

test('非 dev 引擎不显示项目诊断入口', async ({ page }) => {
  // Gin 默认 404 是非信封文本 → 前端探测判路由不存在。
  await page.route('**/api/dev/dialogue-retrieval/status', (route) => route.fulfill({
    status: 404,
    contentType: 'text/plain',
    body: '404 page not found',
  }))
  await login(page)
  const project = page.locator('.tree-project').first()
  await expect(project).toBeVisible()
  await project.click({ button: 'right' })
  await expect(page.getByRole('menuitem', { name: '项目诊断', exact: true })).toHaveCount(0)
})