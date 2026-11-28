#!/usr/bin/env node
import { readFileSync, mkdirSync } from 'node:fs'
import { resolve } from 'node:path'
import { createRequire } from 'node:module'

const require = createRequire(new URL('../../yk-tako-eino/web/package.json', import.meta.url))
const { chromium } = require('@playwright/test')

function arg(name) {
  const index = process.argv.indexOf(`--${name}`)
  if (index < 0 || !process.argv[index + 1]) throw new Error(`missing --${name}`)
  return process.argv[index + 1]
}

arg('base')
const webBase = arg('web-base').replace(/\/$/, '')
const flow = arg('flow')
const session = arg('session')
const mode = arg('mode')
if (!['succeeded', 'waiting', 'navigate'].includes(mode)) throw new Error(`unsupported browser mode: ${mode}`)
const auth = JSON.parse(readFileSync(arg('auth-file'), 'utf8'))

const browser = await chromium.launch({ headless: true })
const page = await browser.newPage({ viewport: { width: 1440, height: 1000 } })
const errors = []
const consoleErrors = []
const failedRequests = []
const flowResponses = []
const mutatingRequests = []
page.on('request', (request) => {
  const path = new URL(request.url()).pathname
  if (request.method() !== 'GET' && (/^\/api\/runs/.test(path) || /^\/api\/flow-notifications\/[^/]+\/dismiss$/.test(path))) {
    mutatingRequests.push(`${request.method()} ${path}`)
  }
})
page.on('pageerror', (error) => errors.push(error.message))
page.on('console', (message) => { if (message.type() === 'error') consoleErrors.push(message.text()) })
page.on('requestfailed', (request) => failedRequests.push(`${request.method()} ${new URL(request.url()).pathname}: ${request.failure()?.errorText}`))
page.on('response', async (response) => {
  const path = new URL(response.url()).pathname
  if (!/^\/api\/flows\/[^/]+(?:\/history)?$/.test(path)) return
  let summary = { path, status: response.status() }
  try {
    const body = await response.json()
    summary = { ...summary, code: body.code, message: body.message, dataKeys: body.data && typeof body.data === 'object' ? Object.keys(body.data) : [] }
  } catch {
    summary.nonJSON = true
  }
  flowResponses.push(summary)
})
try {
  await page.goto(webBase, { waitUntil: 'networkidle' })
  await page.locator('input[name=identifier]').fill(auth.email)
  await page.locator('input[autocomplete=current-password]').fill(auth.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 30000 })

  await page.getByRole('button', { name: 'Flow 通知', exact: true }).click()
  const panel = page.getByRole('region', { name: 'Flow 通知列表' })
  const item = panel.locator('.fn-item').filter({ hasText: flow })
  await item.waitFor({ timeout: 30000 })
  if (mode === 'navigate') {
    await item.locator('.fn-kind').filter({ hasText: '停住了，等你回会话处理或放弃' }).waitFor({ timeout: 30000 })
    const [response] = await Promise.all([
      page.waitForResponse((candidate) => new URL(candidate.url()).pathname === `/api/sessions/${session}` && candidate.request().method() === 'GET', { timeout: 30000 }),
      item.getByRole('button', { name: '去来源会话', exact: true }).click(),
    ])
    if (!response.ok()) throw new Error(`source session navigation returned HTTP ${response.status()}`)
    await panel.waitFor({ state: 'hidden', timeout: 30000 })
    await page.locator('.recent-item.on').waitFor({ timeout: 30000 })
    if (mutatingRequests.length) throw new Error(`navigation caused side effects: ${mutatingRequests.join('; ')}`)
  } else {
    const kind = mode === 'succeeded' ? '已完成' : '停住了，等你回会话处理或放弃'
    await item.locator('.fn-kind').filter({ hasText: kind }).waitFor({ timeout: 30000 })
    await item.getByRole('button', { name: '查看 Flow', exact: true }).click()
  }

  if (mode !== 'navigate') {
    const view = page.locator('.flow-view')
    await view.waitFor({ timeout: 30000 })
    await view.locator('.flow-foot').filter({ hasText: flow }).waitFor({ timeout: 30000 })
    if (mode === 'succeeded') {
      await view.getByText('已完成', { exact: true }).waitFor({ timeout: 30000 })
      await view.getByRole('button', { name: '结果', exact: true }).click()
      await view.locator('.result-pre').waitFor({ timeout: 30000 })
      if (!(await view.locator('.result-pre').innerText()).includes('report_md')) throw new Error('successful Flow result is missing report_md')
      await view.getByText('已发布', { exact: true }).waitFor({ timeout: 30000 })
    } else {
      await view.getByText('等你处理', { exact: true }).waitFor({ timeout: 30000 })
      await view.getByRole('button', { name: '去会话处理', exact: true }).waitFor({ timeout: 30000 })
      await view.getByRole('button', { name: '放弃', exact: true }).waitFor({ timeout: 30000 })
    }
  }
  if (errors.length) throw new Error(`browser page errors: ${errors.join('; ')}`)
  const screenshotDir = process.env.TAKO_BROWSER_SCREENSHOT_DIR
  if (screenshotDir) {
    mkdirSync(screenshotDir, { recursive: true })
    await page.screenshot({ path: resolve(screenshotDir, `flow-${mode}-${flow}.png`), fullPage: true })
  }
  console.log(`FLOW_BROWSER_PASS mode=${mode} flow=${flow}`)
} catch (error) {
  console.error('FLOW_BROWSER_DIAGNOSTIC ' + JSON.stringify({
    url: page.url(),
    errors,
    consoleErrors,
    failedRequests,
    flowResponses,
    body: (await page.locator('body').innerText()).slice(0, 2000),
  }))
  const screenshotDir = process.env.TAKO_BROWSER_SCREENSHOT_DIR
  if (screenshotDir) {
    mkdirSync(screenshotDir, { recursive: true })
    await page.screenshot({ path: resolve(screenshotDir, `flow-${mode}-${flow}-failure.png`), fullPage: true }).catch(() => {})
  }
  throw error
} finally {
  await browser.close()
}
