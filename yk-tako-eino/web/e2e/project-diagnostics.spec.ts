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

// 空查询三路浏览（施工包 §9.3）：hybrid 下空 query 也发 query 端点，ES/Milvus tab 出内容，
// 分数位显示「最近入库」；不强切 PG tab（当前 tab 保持 ES）。
test('hybrid 空查询三路都出内容，分数位显示「最近入库」', async ({ page }) => {
  const queryRequests: { url: URL; body: unknown }[] = []
  const browseRows = dialogueRows.slice(0, 3).map((row) => ({
    runId: row.runId,
    sessionId: row.sessionId,
    passage: row.passage,
    score: 0,
    finishedAt: row.finishedAt,
    indexedAt: row.indexedAt,
  }))

  await page.route('**/api/dev/dialogue-retrieval/**', async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/project')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({ workspaceId: W, name: 'E2E 诊断项目', containerDir: '/tmp/e2e/container', contentDir: '/tmp/e2e/container/content', runtimeDir: '/tmp/e2e/container/runtime', layoutReady: true, needsMigration: false }),
      })
    }
    if (url.pathname.endsWith('/status')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({
          mode: 'hybrid',
          pointer: { indexVersion: 1, esIndex: 'tako_dialogue_e2e', milvusCollection: 'tako_dialogue_e2e' },
          lexical: { kind: 'elasticsearch', index: 'tako_dialogue_e2e', healthy: true },
          vector: { kind: 'milvus', collection: 'tako_dialogue_e2e', healthy: true, embeddingModel: 'e2e-embed', dimensions: 4 },
          coverage: { pending: 0, running: 0, retry: 0, failed: 0, consumerLag: 0, oldestPendingAt: null },
        }),
      })
    }
    if (url.pathname.endsWith('/query')) {
      const body = route.request().postDataJSON() as { query?: string }
      queryRequests.push({ url, body })
      const isBrowse = !body.query?.trim()
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: envelope({
          mode: 'hybrid',
          queryMode: isBrowse ? 'browse' : 'search',
          binding: 'ready',
          lexical: isBrowse ? browseRows : browseRows.map((row) => ({ ...row, score: 1.5 })),
          vector: isBrowse ? browseRows : browseRows.map((row) => ({ ...row, score: 0.9 })),
          merged: [],
        }),
      })
    }
    if (url.pathname.endsWith('/chunks')) {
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

  await login(page)
  await page.goto(path)

  // 默认 PG tab 有内容；切 ES tab：空查询下列表条数 > 0（断言 1）。
  await expect(page.locator('.result-count')).toContainText('共 7 条')
  await page.getByRole('tab', { name: 'ES 词法' }).click()
  await expect(page.locator('.hit')).toHaveCount(3)

  // 断言 2：分数位文案「最近入库」（不是 BM25 分数）。
  await expect(page.locator('.hit-meta span').first()).toHaveText('最近入库')

  // Milvus tab 同样出内容且分数位是「最近入库」。
  await page.getByRole('tab', { name: 'Milvus 语义' }).click()
  await expect(page.locator('.hit')).toHaveCount(3)
  await expect(page.locator('.hit-meta span').first()).toHaveText('最近入库')

  // 空查询确实发了 query 端点且 query 为空串。
  expect(queryRequests.length).toBeGreaterThanOrEqual(1)
  expect(queryRequests[0].body).toMatchObject({ query: '' })

  // 输入查询后分数位恢复 BM25/COSINE 分数（当前停在 Milvus 标签，先切回 ES 断 BM25，
  // 再回 Milvus 断 COSINE——两臂各自的分数位都要恢复）。
  await page.getByLabel('查询文本').fill('发布')
  await page.getByRole('button', { name: '查询', exact: true }).click()
  await page.getByRole('tab', { name: 'ES 词法' }).click()
  await expect(page.locator('.hit-meta span').first()).toHaveText('BM25 1.500000')
  await page.getByRole('tab', { name: 'Milvus 语义' }).click()
  await expect(page.locator('.hit-meta span').first()).toHaveText('COSINE 0.900000')
  expect(queryRequests.at(-1)?.body).toMatchObject({ query: '发布' })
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
test('诊断页页签栏显示项目名，点侧栏项目行就地切换并高亮', async ({ page }) => {
  const { memoryRequests } = await mockDiagnosticApi(page)
  await login(page)
  // 不带 workspaceId 进诊断页：页签栏显示占位「未指定项目」。
  await page.goto('/diagnostics')
  await expect(page.getByTestId('diag-project-name')).toContainText('未指定项目')

  const rows = page.locator('.tree-project')
  await expect(rows.first()).toBeVisible()
  // 点第一个项目行 → 就地切换：URL 带上它的 id，页签栏换名（mock /project 回固定名），行高亮。
  await rows.first().click()
  const firstWid = new URL(page.url()).searchParams.get('workspaceId') ?? ''
  expect(firstWid).toBeTruthy()
  await expect(page.getByTestId('diag-project-name')).toContainText('E2E 诊断项目')
  await expect(page.locator('[data-testid=tree-project-diagnosing]')).toHaveCount(1)

  await shellTabs(page).nth(1).click()
  await expect(page.locator('.memory-card')).toHaveCount(10)
  await expect.poll(() => memoryRequests.at(-1)?.searchParams.get('workspaceId')).toBe(firstWid)

  // 点第二个项目行 → 高亮移动、URL 与后续请求都跟到新项目；当前行再点保持展开/收起。
  const second = rows.nth(1)
  await second.click()
  const secondWid = new URL(page.url()).searchParams.get('workspaceId') ?? ''
  expect(secondWid).toBeTruthy()
  expect(secondWid).not.toBe(firstWid)
  await expect(page.locator('[data-testid=tree-project-diagnosing]')).toHaveCount(1)
  await expect(page.locator('[data-testid=tree-project-diagnosing]')).toHaveText(/.+/)
  await expect.poll(() => memoryRequests.at(-1)?.searchParams.get('workspaceId')).toBe(secondWid)
  // 重复点当前诊断项目行：保持既有展开/收起语义，不换诊断对象、不爆 URL。
  await rows.nth(1).click()
  await expect(page.locator('[data-testid=tree-project-diagnosing]')).toHaveCount(1)
  expect(new URL(page.url()).searchParams.get('workspaceId')).toBe(secondWid)
})

test('Memory items 多选删除：勾选与全选本页、物理删除确认、所有状态都有勾选框', async ({ page }) => {
  // 有状态夹具：5 条 active + 1 条 superseded + 2 条 removed，全部可勾选；delete 模拟物理删行（id 从所有视图消失）。
  const rows: MemoryDiagnosticItem[] = [
    ...Array.from({ length: 5 }, (_, i) => ({
      id: `mem_del_${i}`, layer: 'recall' as const, scope: 'workspace' as const, state: 'active' as const,
      workspace: W, content: `要删的 ${i}`, quote: '', source: 'extracted' as const,
      sourceSessionId: '', sourceRunId: '', sourceSeq: i + 1, supersededBy: null, conflictWith: null,
      validFrom: null, expiresAt: null, createdAt: new Date(Date.UTC(2026, 11, 1, 12 - i)).toISOString(),
      updatedAt: new Date(Date.UTC(2026, 11, 1, 12 - i)).toISOString(), leftActiveAt: null, removedAt: null,
    })),
    { id: 'mem_sup', layer: 'resident', scope: 'workspace', state: 'superseded', workspace: W, content: '历史行', quote: '', source: 'extracted', sourceSessionId: '', sourceRunId: '', sourceSeq: 0, supersededBy: 'mem_del_0', conflictWith: null, validFrom: null, expiresAt: null, createdAt: new Date(Date.UTC(2026, 11, 1, 10)).toISOString(), updatedAt: new Date(Date.UTC(2026, 11, 1, 10)).toISOString(), leftActiveAt: new Date(Date.UTC(2026, 11, 1, 11)).toISOString(), removedAt: null },
    { id: 'mem_rm_0', layer: 'recall', scope: 'workspace', state: 'removed', workspace: W, content: '早删的', quote: '', source: 'user', sourceSessionId: '', sourceRunId: '', sourceSeq: 0, supersededBy: null, conflictWith: null, validFrom: null, expiresAt: null, createdAt: new Date(Date.UTC(2026, 11, 1, 9)).toISOString(), updatedAt: new Date(Date.UTC(2026, 11, 1, 9)).toISOString(), leftActiveAt: new Date(Date.UTC(2026, 11, 1, 9, 30)).toISOString(), removedAt: new Date(Date.UTC(2026, 11, 1, 9, 30)).toISOString() },
    { id: 'mem_rm_1', layer: 'recall', scope: 'workspace', state: 'removed', workspace: W, content: '早删的 2', quote: '', source: 'user', sourceSessionId: '', sourceRunId: '', sourceSeq: 0, supersededBy: null, conflictWith: null, validFrom: null, expiresAt: null, createdAt: new Date(Date.UTC(2026, 11, 1, 8)).toISOString(), updatedAt: new Date(Date.UTC(2026, 11, 1, 8)).toISOString(), leftActiveAt: new Date(Date.UTC(2026, 11, 1, 8, 30)).toISOString(), removedAt: new Date(Date.UTC(2026, 11, 1, 8, 30)).toISOString() },
  ]
  const deletedIds: string[] = []

  await page.route('**/api/dev/dialogue-retrieval/**', async (route) => {
    const url = new URL(route.request().url())
    if (url.pathname.endsWith('/project')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ workspaceId: W, name: '删除夹具项目', containerDir: '/tmp/e2e/del', contentDir: '/tmp/e2e/del/content', runtimeDir: '/tmp/e2e/del/runtime', layoutReady: true, needsMigration: false }) })
    }
    return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ mode: 'pg_search', pointer: null, lexical: null, vector: null, coverage: { pending: 0, running: 0, retry: 0, failed: 0, consumerLag: -1, oldestPendingAt: null } }) })
  })
  // GET 列表（先注册），POST 删除（后注册 = 优先匹配，见 Playwright 路由次序）。
  await page.route('**/api/dev/memory/items?*', async (route) => {
    const url = new URL(route.request().url())
    const limit = Number(url.searchParams.get('limit') ?? 10)
    const offset = Number(url.searchParams.get('offset') ?? 0)
    const filtered = rows.filter((row) => row.state === (url.searchParams.get('state') ?? 'active') && !(row.state === 'active' && deletedIds.includes(row.id)))
    return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ workspaceId: W, mode: 'pipeline', items: filtered.slice(offset, offset + limit), total: filtered.length }) })
  })
  await page.route('**/api/dev/memory/items/delete', async (route) => {
    const body = route.request().postDataJSON() as { workspaceId: string; ids: string[] }
    deletedIds.push(...body.ids)
    return route.fulfill({ status: 200, contentType: 'application/json', body: envelope({ deleted: body.ids, skipped: [] }) })
  })

  await login(page)
  await page.goto(path)
  await shellTabs(page).nth(1).click()

  // 默认视图筛 state=active：5 条 active 行全部带勾选框；未勾选时删除按钮禁用。
  const checks = page.getByTestId('memory-row-check')
  await expect(checks).toHaveCount(5)
  await expect(page.getByTestId('memory-delete-selected')).toBeDisabled()

  // 勾 2 条 → 确认弹窗 → 物理删除成功提示、列表摘掉、勾选清空。
  await checks.nth(0).check()
  await checks.nth(1).check()
  await expect(page.getByTestId('memory-delete-selected')).toHaveText('删除所选 (2)')
  await page.getByTestId('memory-delete-selected').click()
  await expect(page.getByRole('dialog')).toContainText('物理删除')
  await page.getByRole('button', { name: '删除', exact: true }).click()
  await expect(page.getByTestId('memory-delete-note')).toContainText('已删除 2 条')
  await expect(page.getByTestId('memory-row-check')).toHaveCount(3)
  await expect(page.getByTestId('memory-delete-selected')).toBeDisabled()

  // 全选＝当前页：剩余 3 条 active 全中。
  await page.getByTestId('memory-select-all').check()
  await expect(page.getByTestId('memory-delete-selected')).toHaveText('删除所选 (3)')

  // superseded／removed 行同样有勾选框，可单独勾选删除（2026-12-03 用户拍定全状态可删）。
  await page.getByLabel('状态').selectOption('superseded')
  await expect(page.locator('.memory-card')).toHaveCount(1)
  await expect(page.getByTestId('memory-row-check')).toHaveCount(1)
  await page.getByLabel('状态').selectOption('removed')
  await expect(page.locator('.memory-card')).toHaveCount(2)
  await expect(page.getByTestId('memory-row-check')).toHaveCount(2)
})
