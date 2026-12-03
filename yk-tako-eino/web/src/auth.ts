// 登录态（身份层 Cookie 会话，施工包 auth-cookie-session §3）：
// 凭证是 HttpOnly cookie（tako_session），JS 读不到、也不该读——登录与否只能问服务端
// （GET /api/auth/me，boot 探测）。前端不持有、不管理任何票；sessionStorage 只留工作区
// 显示态（id/名字/角色，非凭证），boot 探测成功后回填。多 tab 共享同一个 cookie 罐，
// 天然统一：任一 tab 登录/登出/换工作区，其余 tab 下一次请求即随服务端会话行对齐，
// 不需要任何跨 tab 广播（旧 BroadcastChannel 的变更失效通知与此无关，仍在 mutation.ts）。
import { ref } from 'vue'

const tenantKey = 'tako.configure.tenant'
const tenantNameKey = 'tako.configure.tenantName'
const roleKey = 'tako.configure.role'

export function readTenant(): { id: string; name: string; role: string } {
  return {
    id: sessionStorage.getItem(tenantKey) || '',
    name: sessionStorage.getItem(tenantNameKey) || '',
    role: sessionStorage.getItem(roleKey) || '',
  }
}

// authState 只有服务端说了算：boot 探测/登录成功置 true；登出，或任何请求撞上
// 401（会话已死——cookie 缺失/过期/被撤/工作区失效，浏览器端不区分原因）置 false。
export const authState = ref(false)
// boot 探测是否已完成：完成前页面不弹登录表单，否则每次刷新先闪一下登录页。
export const authBooted = ref(false)
// 被登出的原因：true = 服务端明确拒绝（会话过期/被撤销），登录表单要说一句「登录已过期」。
// 用户自己点「退出」不置这个标记——同一张表单，两种来路不能长成一模一样。
export const authExpired = ref(false)
// 当前工作区单独做成响应式：切换时人已经登录，authState 仍是 true，顶栏要靠这里改名字和角色。
export const tenantState = ref(readTenant())

// 顶栏角色来自显示态。改自己的角色或转走所有者之后，人还停在这个工作区，
// 没有一次新的 switch-tenant 把 role 写回来，所以成员页重拉名单后单独记一笔。
export function rememberRole(role: string) {
  const cur = readTenant()
  if (!cur.id || cur.role === role) return
  sessionStorage.setItem(roleKey, role)
  tenantState.value = { id: cur.id, name: cur.name, role }
}

function saveTenant(id: string, name: string, role: string) {
  sessionStorage.setItem(tenantKey, id)
  sessionStorage.setItem(tenantNameKey, name)
  sessionStorage.setItem(roleKey, role)
  tenantState.value = { id, name, role }
}

// reason='expired' = 服务端把用户登出（会话无效），不是用户自己要退。表单据此解释来路。
export function clearAuth(reason?: 'expired') {
  sessionStorage.removeItem(tenantKey)
  sessionStorage.removeItem(tenantNameKey)
  sessionStorage.removeItem(roleKey)
  tenantState.value = { id: '', name: '', role: '' }
  authExpired.value = reason === 'expired'
  authState.value = false
}

// login / switch-tenant 响应 data 里前端消费的两块（token 字段照发但对浏览器无意义，
// 见施工包 §4：cookie 路径保持响应体形状不变）。
type SessionBody = {
  activeTenant: { id: string; name: string }
  memberships: { tenantId: string; tenantName?: string; role: string }[]
}

export type LoginResult = { ok: true } | { ok: false; status: number; message: string }

export async function loginWithPassword(identifier: string, password: string): Promise<LoginResult> {
  let res: Response
  try {
    res = await fetch('/api/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ identifier, password }),
    })
  } catch {
    return { ok: false, status: 0, message: '连不上引擎' }
  }
  const body = (await res.json().catch(() => null)) as { code?: number; message?: string; data?: SessionBody } | null
  if (!res.ok || !body || body.code !== 0 || !body.data) {
    return { ok: false, status: res.status, message: body?.message || '登录失败' }
  }
  const data = body.data
  const role = data.memberships.find((m) => m.tenantId === data.activeTenant.id)?.role || ''
  saveTenant(data.activeTenant.id, data.activeTenant.name, role)
  authExpired.value = false
  authState.value = true
  return { ok: true }
}

export type SwitchResult = { ok: true } | { ok: false; status: number; code: number; message: string }

// 切换工作区：cookie 路径（不带 Authorization 头），body 只要求 {tenantId}——服务端在
// 一个事务里轮换 sid（旧 cookie 立即失效）并把新 cookie 写进响应头。401 = 会话已死，
// 清登录态退回登录表单；403 111204 = 非目标工作区成员。
export async function switchTenant(tenantId: string): Promise<SwitchResult> {
  let res: Response
  try {
    res = await fetch('/api/auth/switch-tenant', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ tenantId }),
    })
  } catch {
    return { ok: false, status: 0, code: 0, message: '连不上引擎' }
  }
  const body = (await res.json().catch(() => null)) as { code?: number; message?: string; data?: SessionBody } | null
  if (res.status === 401) {
    clearAuth()
    return { ok: false, status: 401, code: body?.code ?? 111102, message: body?.message || '登录已失效，请重新登录' }
  }
  if (!res.ok || !body || body.code !== 0 || !body.data?.activeTenant) {
    return { ok: false, status: res.status, code: body?.code ?? 0, message: body?.message || '切换失败' }
  }
  const data = body.data
  const role = data.memberships.find((m) => m.tenantId === data.activeTenant.id)?.role || ''
  saveTenant(data.activeTenant.id, data.activeTenant.name, role)
  return { ok: true }
}

// 退出登录：调服务端销行（logout 同时撤该用户全部 refresh 票并清 cookie），再清本地显示态。
// 请求失败不阻塞本地登出——会话可能早已失效；不清服务端行的话，boot 探测会把会话「复活」。
export async function logout() {
  try {
    await fetch('/api/auth/logout', { method: 'POST' })
  } catch {
    /* 引擎不可达也要把本地态清掉 */
  }
  clearAuth()
}

// boot 登录态探测（施工包 §3「登录态探测」行）：HttpOnly cookie JS 读不到，
// 刷新/重开浏览器后只能问服务端。探测结果只决定 authState；工作区显示态从 /me 回填。
export async function bootAuth(): Promise<void> {
  try {
    const res = await fetch('/api/auth/me')
    const body = (await res.json().catch(() => null)) as {
      code?: number
      data?: { tenantId: string; role: string; memberships: { tenantId: string; tenantName: string; role: string }[] }
    } | null
    if (res.ok && body?.code === 0 && body.data) {
      const me = body.data
      const row = me.memberships.find((m) => m.tenantId === me.tenantId)
      saveTenant(me.tenantId, row?.tenantName || '', me.role || row?.role || '')
      authExpired.value = false
      authState.value = true
      return
    }
    clearAuth()
  } catch {
    // 连不上引擎：探测不出结果，按未登录处理（用户提交登录时自然会再试）。
    clearAuth()
  } finally {
    authBooted.value = true
  }
}

// 所有需要登录的请求都走这里：同源 fetch 自动带 cookie（credentials 默认 same-origin）。
// 401 = 服务端会话已死，就地清登录态，页面随 authState 退回登录表单；不再有刷新重试。
export async function authFetch(url: string, init?: RequestInit): Promise<Response> {
  const res = await fetch(url, init)
  if (res.status === 401) clearAuth()
  return res
}
