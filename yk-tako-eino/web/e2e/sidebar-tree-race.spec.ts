import { test, expect, type Page } from '@playwright/test'
import { login } from './helpers'

// 删除广播与在飞重拉的竞态（回归守卫，doc/31 §11.3.1）。
//
// 会发生什么：别的窗口删掉一场会话，本窗口侧栏要把那一行摘掉。可这时本窗口可能正有
// 一次侧栏重拉**在飞**——它的响应是删除之前取的快照，那一行还在。响应落地时整棵树被
// 覆盖回去，刚删掉的会话又冒回侧栏，点进去是 404 死链。
//
// 为什么这条能确定性复现：把 /api/sessions 的响应闸住，删广播落在窗口里 → 放行在飞
// 的重拉 → 看 A 行是否回来。替身恒回 A、B（删除不改变服务端列表），所以「A 回来」
// 只可能来自前端拿旧快照盖回去。
//
// 2026-12-05 之前这条断言是 `expect(after).toBe(1)`（断言竞态能复现，施工期诊断用）；
// 修法落地后 A 不该再回来，改成 `toBe(0)`——它从「能复现的诊断」变成机器可重跑的守卫。

const A = 's_e2e_a'
const B = 's_e2e_b'
const W = 'w_e2e'

test('删除广播落在在飞重拉里：已删的会话不会回到侧栏', async ({ page }) => {
  const json = (data: unknown) => JSON.stringify({ code: 0, message: '', data })
  let hold = false
  let release!: () => void
  const gate = new Promise<void>((r) => {
    release = r
  })
  await page.route('**/api/**', async (route) => {
    const path = new URL(route.request().url()).pathname
    if (path === '/api/sessions') {
      if (hold) await gate
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({
          sessions: [
            { id: A, title: 'E2E 会话 A', visibility: 'private', owner: true, createdAt: '2026-11-01T10:00:00Z', workspaceId: W },
            { id: B, title: 'E2E 会话 B', visibility: 'private', owner: true, createdAt: '2026-11-01T09:00:00Z', workspaceId: W },
          ],
        }),
      })
    }
    if (path === '/api/workspaces') {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({
          workspaces: [{ id: W, name: 'E2E 项目', createdAt: '2026-11-01T00:00:00Z', visibility: 'private', owner: true, isDefault: true }],
        }),
      })
    }
    if (path.endsWith('/log')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: json({ rows: [], nextOffset: 0 }) })
    }
    if (path.endsWith('/subagents')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: json({ subagents: [] }) })
    }
    if (path.endsWith('/questions')) {
      return route.fulfill({ status: 200, contentType: 'application/json', body: json([]) })
    }
    if (path.startsWith('/api/sessions/')) {
      return route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: json({ liveRunId: '', runlogOffset: 0, lastRunStatus: '', lastRunId: '', workspaceId: W }),
      })
    }
    return route.continue()
  })

  const countA = () => page.locator('.recent-item').filter({ hasText: 'E2E 会话 A' }).count()

  await login(page)
  await page.locator('.recent-item').filter({ hasText: 'E2E 会话 A' }).click()
  await page.locator('.recent-item').filter({ hasText: 'E2E 会话 B' }).click()
  await page.waitForTimeout(300)
  expect(await countA()).toBe(1)

  // 闸住下一次 /api/sessions：点 A 再点 B 触发重拉，让它停在飞。
  hold = true
  await page.locator('.recent-item').filter({ hasText: 'E2E 会话 A' }).click()
  await page.locator('.recent-item').filter({ hasText: 'E2E 会话 B' }).click()
  await page.waitForTimeout(300)

  // 别的窗口删掉了 A。
  const tenantId = await page.evaluate(() => sessionStorage.getItem('tako.configure.tenant'))
  await page.evaluate((tid) => {
    const ch = new BroadcastChannel('tako.mutations')
    ch.postMessage({ sourceId: 'e2e-other-tab', tenantId: tid, evt: { type: 'session_deleted', id: 's_e2e_a' } })
    ch.close()
  }, tenantId)
  await page.waitForTimeout(300)
  expect(await countA()).toBe(0)

  // 放行在飞的重拉：它的快照里 A 还在——A 不该因此回到侧栏（墓碑滤掉它）。
  release()
  await page.waitForTimeout(600)
  expect(await countA()).toBe(0)
})
