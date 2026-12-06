// 配置页的请求层。登录态在 auth.ts，与对话页共用同一份 token。
import { authFetch } from './auth'

export type Envelope<T> = { code: number; message: string; data: T | null }

export type ToolPolicy = { mode: string; names: string[] }

export type AgentRow = {
  id: string
  defaultId: string
  source: 'default' | 'override' | 'custom' | string
  overridden: boolean
  name: string
  description: string
  spec: string
  modelRef: string
  toolPolicy: ToolPolicy
  visibility: string
}

export type McpServer = { command: string; args: string[]; env: Record<string, string> }

export type RuntimeConfig = {
  modelRef: string
  mcpServers: Record<string, McpServer>
  secrets: Record<string, string>
  sandbox: { network: boolean }
  // 组织级的两格（契约 §7）：没配是 null。这两个键在 PUT 的 body 里**缺席 = 不动这一格**，
  // 所以「保存模型设置」那张老卡片不带它们（带了就变成覆盖）。
  memoryExtract?: ModelSlotView | null
  embedding?: ModelSlotView | null
}

export type McpItem = { name: string; state: string; tools: string[]; reason?: string }

// ===== 模型配置面（doc/109 第一包 M4；逐字段形状见 tmp/109-tako-mem/契约-模型配置面.md）=====

/** 三格的格名，逐字：`memory.extract` 中间有一个点。 */
export type ModelSlotName = 'agent' | 'memory.extract' | 'embedding'

/**
 * 一格的**视图**（契约 §1）：读出来的形状里永远没有密钥明文，只有指纹。
 * 没填的那一格整个是 null（不是 {}，不是空串）。
 */
export type ModelSlotView = {
  ref: string
  baseUrl: string
  protocol: string
  keyFP: string
  /** 组织级那两格没有这个字段（契约 §7）；用户级三格有。 */
  updatedAt?: string
}

/** 写一格的请求体（契约 §4）。 */
export type ModelSlotWrite = {
  ref: string
  baseUrl?: string
  protocol?: string
  /**
   * 密钥：缺席 或 `••••`（U+2022 ×4）= 保留旧密钥；空串 = 清掉密钥。
   * 前端永远拿不到明文，所以「用户没动密钥框」时这个键**不出现在请求体里**。
   */
  apiKey?: string
}

/** 一格此刻生效的那一份（契约 §3）：级别、引用、地址、协议、指纹、缓存命名空间。 */
export type ModelSlotEffective = {
  slot: ModelSlotName
  level: 'user' | 'org' | 'instance' | 'none'
  ref: string
  baseUrl: string
  protocol: string
  keyFP: string
  origin: string
}

/** 三格的视图；三个键永远都在（契约 §2），没配的那格是 null。 */
export type ModelSlotViews = { slots: Record<ModelSlotName, ModelSlotView | null> }

/** 三格此刻生效的那一份；三个键永远都在（契约 §3）。 */
export type ModelSlotEffectives = { slots: Record<ModelSlotName, ModelSlotEffective> }

/**
 * 模型配置面的业务码（契约 §8）。页面按 `code` 分支，**不拆 message 句子**判断错误原因——
 * message 是给人看的中文提示，直接弹给用户。
 */
export const MODEL_SLOT_CODE = {
  badSlot: 121001, // :slot 不是三个格名之一
  badRef: 121002, // ref 格式不对
  badBaseUrl: 121003, // 地址不合法，或内网地址而实例没放开
  badApiKey: 121004, // 密钥格式不对
  keyVendorChanged: 121005, // apiKey 给了 ••••，但厂商或地址变了
  forbidden: 121006, // 改的不是自己的格，又不是本组织管理员
  notMember: 121007, // 这位用户不是本组织成员
  notAssembled: 121008, // 模型配置模块没有装配
  embeddingRejected: 121009, // embedding 格存不了
} as const

/**
 * 调用结果：成功时 `data` 可能是 null（那一格没配——GET 一个没配的格就是它）；
 * 失败时带业务码与给人看的 message。
 */
export type SlotResult<T> =
  | { ok: true; data: T | null }
  | { ok: false; code: number; message: string; status: number }

export async function api<T>(method: string, path: string, body?: unknown): Promise<{ status: number; body: Envelope<T> }> {
  const headers: Record<string, string> = {}
  let payload: string | undefined
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    payload = JSON.stringify(body)
  }
  const res = await authFetch(path, { method, headers, body: payload })
  if (res.status === 204) {
    return { status: 204, body: { code: 0, message: '', data: null } }
  }
  const text = await res.text()
  if (!text) {
    return { status: res.status, body: { code: res.ok ? 0 : -1, message: '', data: null } }
  }
  const parsed = JSON.parse(text) as Envelope<T>
  return { status: res.status, body: parsed }
}

// ===== 模型配置面的端点（契约 §2–§6）=====

// slotCall 是模型配置面这些端点的唯一入口：成功剥出 data，失败带业务码与 message。
// 「成功但 data 是 null」是一种合法结果（那一格没配），所以不能拿 data 判成败——只认 code。
async function slotCall<T>(method: string, path: string, body?: unknown): Promise<SlotResult<T>> {
  try {
    const res = await api<T>(method, path, body)
    const env = res.body
    if (env.code !== 0) {
      return { ok: false, code: env.code, message: env.message || '请求失败', status: res.status }
    }
    return { ok: true, data: env.data }
  } catch {
    return { ok: false, code: -1, message: '连不上引擎', status: 0 }
  }
}

function slotPath(slot: ModelSlotName): string {
  // `memory.extract` 中间有一个点——点在路径里合法，encodeURIComponent 也不会动它。
  return encodeURIComponent(slot)
}

/** 用户自己的三格视图（契约 §2）。 */
export async function getMyModelSlots(): Promise<SlotResult<ModelSlotViews>> {
  return slotCall<ModelSlotViews>('GET', '/api/me/model-slots')
}

/** 用户自己的三格此刻生效的那一份（契约 §3）。 */
export async function getMyEffectiveModelSlots(): Promise<SlotResult<ModelSlotEffectives>> {
  return slotCall<ModelSlotEffectives>('GET', '/api/me/model-slots/effective')
}

/** 写用户自己的一格（契约 §4）。 */
export async function putMyModelSlot(slot: ModelSlotName, body: ModelSlotWrite): Promise<SlotResult<ModelSlotView>> {
  return slotCall<ModelSlotView>('PUT', `/api/me/model-slots/${slotPath(slot)}`, body)
}

/** 清掉用户自己的一格（契约 §5）。 */
export async function deleteMyModelSlot(slot: ModelSlotName): Promise<SlotResult<null>> {
  return slotCall<null>('DELETE', `/api/me/model-slots/${slotPath(slot)}`)
}

/** 管理员代配：读被代配那位的那一格（契约 §6）。没配时 data 是 null。 */
export async function getMemberModelSlot(
  tenantId: string,
  userId: string,
  slot: ModelSlotName,
): Promise<SlotResult<ModelSlotView>> {
  return slotCall<ModelSlotView>(
    'GET',
    `/api/tenants/${tenantId}/members/${encodeURIComponent(userId)}/model-slots/${slotPath(slot)}`,
  )
}

/** 管理员代配：写被代配那位的一格（契约 §6）。 */
export async function putMemberModelSlot(
  tenantId: string,
  userId: string,
  slot: ModelSlotName,
  body: ModelSlotWrite,
): Promise<SlotResult<ModelSlotView>> {
  return slotCall<ModelSlotView>(
    'PUT',
    `/api/tenants/${tenantId}/members/${encodeURIComponent(userId)}/model-slots/${slotPath(slot)}`,
    body,
  )
}

/** 管理员代配：清掉被代配那位的一格（契约 §6）。 */
export async function deleteMemberModelSlot(
  tenantId: string,
  userId: string,
  slot: ModelSlotName,
): Promise<SlotResult<null>> {
  return slotCall<null>(
    'DELETE',
    `/api/tenants/${tenantId}/members/${encodeURIComponent(userId)}/model-slots/${slotPath(slot)}`,
  )
}
