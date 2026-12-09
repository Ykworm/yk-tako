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
 * providerId/reasoningLevel 是 doc/111 的可选键：空值时键整个缺席。
 */
export type ModelSlotView = {
  ref: string
  baseUrl: string
  protocol: string
  keyFP: string
  /** 组织级那两格没有这个字段（契约 §7）；用户级三格有。 */
  updatedAt?: string
  /** 级联选的供应商（doc/111）。缺席 = 手填 ref。 */
  providerId?: string
  /** 思考档位（doc/111）。缺席 = 不调。 */
  reasoningLevel?: string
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
  /** 级联选的供应商（doc/111）：与 ref 的厂商前缀一致；缺席 = 手填。 */
  providerId?: string
  /** 思考档位（doc/111）：∈ 目录里该模型的 reasoningValues；缺席 = 不调。 */
  reasoningLevel?: string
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
  providerId?: string
  reasoningLevel?: string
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

// ===== 模型供应商页（doc/111 M2/M5）=====

/** 目录里的一条模型（去密钥版；reasoningValues 只在该模型有档位表时出现）。 */
export type CatalogModel = {
  id: string
  name: string
  kind: 'chat' | 'embedding' | string
  vision: boolean
  contextWindow?: number
  maxOutputTokens?: number
  capabilities?: {
    image?: boolean
    video?: boolean
    pdf?: boolean
    toolCall?: boolean
    jsonSchema?: boolean
    nativeWebSearch?: boolean
  }
  reasoningValues?: string[]
}

/** 目录里的一家供应商（去密钥版；**没有 patches**——patch 是引擎渲染细节，不进浏览器）。 */
export type CatalogProvider = {
  id: string
  name: string
  group?: string
  logo?: string
  keyManagementUrl?: string
  entry?: 'standard' | 'coding-plan' | 'agent-plan' | 'relay' | string
  verified: boolean
  protocol: string
  baseURL: string
  apiKeyEnv: string
  models: CatalogModel[]
}

/** 目录端点的响应：模板 + 本租户已启用的供应商 id 列表。 */
export type ProviderCatalog = {
  providers: CatalogProvider[]
  enabled: string[]
}

/** 拉目录（登录即可）。 */
export async function getProviderCatalog(): Promise<SlotResult<ProviderCatalog>> {
  return slotCall<ProviderCatalog>('GET', '/api/providers/catalog')
}

/** 租户级一家供应商的配置视图（admin；密钥永不回显，只回指纹）。 */
export type TenantProviderView = {
  providerId: string
  baseUrl: string
  enabled: boolean
  keyFP: string
  updatedAt: string
}

/** 写一家的请求体：apiKey 三态（缺席=保留、空串=清掉、有值=新封）；enabled 缺席=保留现状。 */
export type TenantProviderWrite = {
  apiKey?: string
  baseUrl?: string
  enabled?: boolean
}

export async function listTenantProviders(tenantId: string): Promise<SlotResult<{ providers: TenantProviderView[] }>> {
  return slotCall<{ providers: TenantProviderView[] }>('GET', `/api/tenants/${tenantId}/providers`)
}

export async function putTenantProvider(
  tenantId: string,
  providerId: string,
  body: TenantProviderWrite,
): Promise<SlotResult<TenantProviderView>> {
  return slotCall<TenantProviderView>(
    'PUT',
    `/api/tenants/${tenantId}/providers/${encodeURIComponent(providerId)}`,
    body,
  )
}

export async function deleteTenantProvider(tenantId: string, providerId: string): Promise<SlotResult<null>> {
  return slotCall<null>('DELETE', `/api/tenants/${tenantId}/providers/${encodeURIComponent(providerId)}`)
}

/** 网络工具配置视图（admin）。 */
export type WebToolsView = {
  vendor: string
  baseUrl: string
  keyFP: string
  updatedAt: string
}

/** 写网络工具的请求体：apiKey 三态同上。 */
export type WebToolsWrite = {
  vendor?: string
  baseUrl?: string
  apiKey?: string
}

export async function getWebTools(tenantId: string): Promise<SlotResult<WebToolsView>> {
  return slotCall<WebToolsView>('GET', `/api/tenants/${tenantId}/web-tools`)
}

export async function putWebTools(tenantId: string, body: WebToolsWrite): Promise<SlotResult<WebToolsView>> {
  return slotCall<WebToolsView>('PUT', `/api/tenants/${tenantId}/web-tools`, body)
}

// ===== LLM 网关（doc/112 M1/M3/M4）=====

/** 网关连接视图（admin；凭证永不回显，只回 tokenFP）。 */
export type GatewayView = {
  baseUrl: string
  enabled: boolean
  tokenFP: string
  updatedAt: string
}

/** 写网关连接的请求体：adminToken 三态（缺席=保留、空串=清掉、有值=新封）。 */
export type GatewayWrite = {
  baseUrl?: string
  adminToken?: string
  enabled?: boolean
}

export async function getGateway(tenantId: string): Promise<SlotResult<GatewayView>> {
  return slotCall<GatewayView>('GET', `/api/tenants/${tenantId}/gateway`)
}

export async function putGateway(tenantId: string, body: GatewayWrite): Promise<SlotResult<GatewayView>> {
  return slotCall<GatewayView>('PUT', `/api/tenants/${tenantId}/gateway`, body)
}

/** 代配 VK 的视图（永不回 VK 明文）。 */
export type GatewayKeyView = {
  userId: string
  keyFP: string
  budgetMax: number
  resetDuration: string
  status: string
  usageCost: number
}

export async function listGatewayKeys(tenantId: string): Promise<SlotResult<{ keys: GatewayKeyView[] }>> {
  return slotCall<{ keys: GatewayKeyView[] }>('GET', `/api/tenants/${tenantId}/gateway/keys`)
}

/** 改额度 / 禁用 / 启用。 */
export async function putGatewayKey(
  tenantId: string,
  userId: string,
  body: { budget?: { maxLimit: number; resetDuration: string }; disable?: boolean },
): Promise<SlotResult<GatewayKeyView>> {
  return slotCall<GatewayKeyView>(
    'PUT',
    `/api/tenants/${tenantId}/gateway/keys/${encodeURIComponent(userId)}`,
    body,
  )
}

/** 对账并排的一行（网关 per-VK vs 本地 per-keyFP）。 */
export type GatewayUsageRow = {
  userId: string
  keyFP: string
  gateway: { prompt: number; completion: number; total: number; cost: number; calls: number }
  local: { prompt: number; completion: number; total: number; calls: number }
  delta: { total: number; calls: number }
}

export async function getGatewayUsage(
  tenantId: string,
  from?: string,
  to?: string,
): Promise<SlotResult<{ rows: GatewayUsageRow[] }>> {
  const q = new URLSearchParams()
  if (from) q.set('from', from)
  if (to) q.set('to', to)
  const suffix = q.size ? `?${q.toString()}` : ''
  return slotCall<{ rows: GatewayUsageRow[] }>('GET', `/api/tenants/${tenantId}/gateway/usage${suffix}`)
}

/** 经网关代配一格（doc/112 M3）：开/复用 VK → 写格（网关地址＋VK）→ 推 tm。 */
export async function postMemberGatewaySlot(
  tenantId: string,
  userId: string,
  body: {
    slot: ModelSlotName
    ref: string
    reasoningLevel?: string
    budget?: { maxLimit: number; resetDuration: string }
  },
): Promise<SlotResult<ModelSlotView>> {
  return slotCall<ModelSlotView>(
    'POST',
    `/api/tenants/${tenantId}/members/${encodeURIComponent(userId)}/gateway-slot`,
    body,
  )
}
