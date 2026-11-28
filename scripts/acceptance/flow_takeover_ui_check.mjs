#!/usr/bin/env node
// Flow takeover → recovery-round UI final review (doc/95 §8, 施工包 §9 浏览器终审).
// Shares the runner interface with flow_notification_ui_check.mjs: --base is the
// isolated engine, --web-base the Vite dev server proxying /api to it, --flow the
// waiting_user Flow created by the wrapping shell script, --session its source.
//
// Scenarios:
//   1. no 「接手处理」 button anywhere (header + recovery tab)
//   2. recovery-tab copy + panel fn-note carry the new wording
//   3. 「去会话处理」 switches to the source session and sends exactly one seed bubble
//   4. with the seed run suspended on a pending ask_user question, clicking again
//      (and the notification-center 「去来源会话」) does NOT send a second seed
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
const flow = arg('flow')
const evidenceDir = arg('evidence-dir')
mkdirSync(evidenceDir, { recursive: true })
const auth = JSON.parse(readFileSync(arg('auth-file'), 'utf8'))

let failed = 0
function pass(label) { console.log(`PASS ${label}`) }
function fail(label) { failed += 1; console.log(`FAIL ${label}`) }
function eq(label, expected, actual) {
  if (String(expected) === String(actual)) pass(label)
  else fail(`${label}: expected [${expected}] actual [${actual}]`)
}

const SEED_HEAD = `接手处理 Flow ${flow}`
const RECOVERY_COPY = '「去会话处理」回到来源会话并触发一轮主 Agent：它先读现场、向你解释问题，再用问卡问方向'
const FN_NOTE = '「去会话处理」跳来源会话并触发主 Agent 恢复轮（先解释再问方向）；销账仍只在真正接手或放弃时。'
const QUESTION_TEXT = '这个 Flow 停在 waiting_user：你想怎么继续？'

async function seedBubbleCount(page) {
  return page.locator('.turn.user .bubble-text', { hasText: SEED_HEAD }).count()
}

const browser = await chromium.launch({ headless: true })
try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
  const page = await context.newPage()
  await page.goto(webBase, { waitUntil: 'networkidle' })
  await page.locator('input[name=identifier]').fill(auth.email)
  await page.locator('input[autocomplete=current-password]').fill(auth.password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.getByRole('button', { name: '新对话', exact: true }).waitFor({ timeout: 30000 })

  // —— 通知中心：fn-note 新文案 + 从面板打开 Flow 详情 ——
  const bell = page.getByRole('button', { name: 'Flow 通知', exact: true })
  await bell.click()
  const panel = page.getByRole('region', { name: 'Flow 通知列表' })
  await panel.waitFor({ state: 'visible', timeout: 10000 })
  const item = panel.locator('.fn-item').filter({ hasText: flow }).first()
  await item.waitFor({ timeout: 20000 })
  eq('panel fn-note carries the new wording', FN_NOTE, (await panel.locator('.fn-note').textContent())?.trim())
  await item.getByRole('button', { name: '查看 Flow' }).click()
  await panel.waitFor({ state: 'detached', timeout: 15000 })

  // —— FlowView：waiting_user 落在恢复页签，「接手处理」两处都查不到，文案为新描述 ——
  const view = page.locator('.flow-view')
  await view.waitFor({ state: 'visible', timeout: 15000 })
  await page.waitForFunction(
    (f) => document.querySelector('.flow-view')?.textContent?.includes(f) && document.querySelector('.flow-badge')?.textContent === '等你处理',
    flow,
    { timeout: 30000 },
  )
  pass('flow detail opened on the recovery tab (waiting_user)')
  eq('no 「接手处理」 button in header', 0, await view.locator('.flow-actions button', { hasText: '接手处理' }).count())
  eq('no 「接手处理」 button in the recovery tab', 0, await view.locator('.waiting-card button', { hasText: '接手处理' }).count())
  const waitingCopy = (await view.locator('.waiting-card p').textContent())?.trim() ?? ''
  eq('recovery tab copy is the new description', true, waitingCopy.startsWith(RECOVERY_COPY))

  // —— 「去会话处理」→ 来源会话，恰好一条种子气泡 ——
  await view.locator('.waiting-card').getByRole('button', { name: '去会话处理' }).click()
  await page.locator('.turn.user .bubble-text', { hasText: SEED_HEAD }).first().waitFor({ timeout: 30000 })
  pass('「去会话处理」jumped to the source session and sent the pointer seed')
  eq('exactly one seed bubble after the first click', 1, await seedBubbleCount(page))

  // —— 种子 run 挂起在 ask_user 问卡上 ——
  await page.locator('.ask-question', { hasText: QUESTION_TEXT }).waitFor({ timeout: 120000 })
  pass('seed run suspended on the ask_user question card')
  eq('still exactly one seed bubble while the question is pending', 1, await seedBubbleCount(page))

  // —— 问卡 pending 时立即再点：幂等，不重发 ——
  await view.locator('.waiting-card').getByRole('button', { name: '去会话处理' }).click()
  await page.waitForTimeout(3000)
  eq('second 「去会话处理」 click did not resend the seed', 1, await seedBubbleCount(page))

  // —— 通知中心「去来源会话」同断言 ——
  await bell.click()
  await panel.waitFor({ state: 'visible', timeout: 10000 })
  await item.getByRole('button', { name: '去来源会话' }).click()
  await panel.waitFor({ state: 'detached', timeout: 15000 })
  await page.waitForTimeout(3000)
  eq('notification 「去来源会话」 did not resend the seed', 1, await seedBubbleCount(page))

  await page.screenshot({ path: `${evidenceDir}/ui-takeover.png`, fullPage: false })
  pass('takeover screenshot saved')
  await context.close()
} catch (error) {
  failed += 1
  console.log(`FAIL takeover: ${error?.message ?? error}`)
} finally {
  await browser.close()
}
if (failed > 0) {
  console.log(`FLOW_TAKEOVER_UI_FAIL failures=${failed}`)
  process.exit(1)
}
console.log('FLOW_TAKEOVER_UI_PASS')
