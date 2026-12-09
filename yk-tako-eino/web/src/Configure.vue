<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import {
  api,
  deleteMyModelSlot,
  deleteTenantProvider,
  getMyEffectiveModelSlots,
  getMyModelSlots,
  getGateway,
  getGatewayUsage,
  getWebTools,
  listGatewayKeys,
  listTenantProviders,
  putMyModelSlot,
  putTenantProvider,
  putGateway,
  putGatewayKey,
  putWebTools,
  type AgentRow,
  type McpItem,
  type McpServer,
  type ModelSlotEffective,
  type ModelSlotName,
  type ModelSlotView,
  type ModelSlotWrite,
  type RuntimeConfig,
  type TenantProviderView,
  type ToolPolicy,
  type GatewayKeyView,
  type GatewayUsageRow,
  type GatewayView,
  type WebToolsView,
} from './configureApi'
import { authState, loginWithPassword, readTenant, tenantState } from './auth'
import ConfirmDialog from './ConfirmDialog.vue'
import MembersView from './MembersView.vue'
import ModelSlotCard from './ModelSlotCard.vue'
import { SLOT_META, SLOT_ORDER, slotErrorText } from './modelSlot'
import { loadProviderCatalog, providerCatalog } from './providerCatalog'

const props = defineProps<{ page: 'agents' | 'team' }>()

const account = ref('')
const password = ref('')
const showPassword = ref(false)
const tenant = ref(readTenant())
const banner = ref('')
const note = ref('')
const busy = ref(false)
const confirming = ref(false)
let noteTimer = 0

function flash(message: string) {
  note.value = message
  window.clearTimeout(noteTimer)
  noteTimer = window.setTimeout(() => {
    if (note.value === message) note.value = ''
  }, 2400)
}

// 登录态是共享的：对话页登录过，这里直接是已登录；这里退出，对话页也退回登录表单。
const loggedIn = computed(() => authState.value)

// status 只决定「是不是失败」（code !== 0 已说明），不进文案：用户不需要 409/400 这些网关语义，
// 「这个名字已经有一份配置」本身就是完整的一句话。
function show(_status: number, message: string, code: number) {
  banner.value = code === 0 ? '' : message || '请求失败'
}

// 模型配置面的失败提示：message 是服务端给的中文提示，直接弹给用户；
// 只在 121005 上补一句「密钥要重新填一次」（见 modelSlot.ts 的说明）。
function showSlotError(code: number, message: string) {
  banner.value = slotErrorText(code, message)
}

async function login() {
  banner.value = ''
  busy.value = true
  try {
    const res = await loginWithPassword(account.value, password.value)
    if (!res.ok) {
      banner.value = res.message
      return
    }
    tenant.value = readTenant()
    password.value = ''
    await reload()
  } finally {
    busy.value = false
  }
}

const tab = ref<'root' | 'subagent'>('root')
// 团队设置页下面四个标签：设置（组织级配置）、我的模型（用户自己的三格）、模型供应商
// （目录卡片 + 网络工具，admin）、成员。
// 「我的模型」对全体成员开放——它只改自己那一份，跟是不是管理员无关。
const teamSub = ref<'settings' | 'mine' | 'providers' | 'members'>((() => {
  const saved = sessionStorage.getItem('tako.team.sub.' + readTenant().id)
  return saved === 'members' || saved === 'mine' || saved === 'providers' ? saved : 'settings'
})())
watch(teamSub, (value) => {
  const id = readTenant().id
  if (id) sessionStorage.setItem('tako.team.sub.' + id, value)
})
const agents = ref<AgentRow[]>([])
const selected = ref<AgentRow | null>(null)
const namesText = ref('')
const creating = ref(false)

function policyLine(p: ToolPolicy): string {
  const names = (p.names || []).join('、')
  if (p.mode === 'allow') return names ? `只用 ${names}` : '只用列出的工具'
  if (p.mode === 'exclude') return names ? `不用 ${names}` : '排除列出的工具'
  if (p.mode === 'none') return '不用工具'
  return '继承工具'
}

function sourceLabel(source: string): string {
  if (source === 'override') return '已覆盖'
  if (source === 'custom') return '自定义'
  return '默认'
}

async function loadAgents() {
  if (!loggedIn.value) return
  const res = await api<{ agents: AgentRow[] }>('GET', `/api/tenants/${tenant.value.id}/agents?kind=${tab.value}`)
  if (res.body.code !== 0 || !res.body.data) {
    show(res.status, res.body.message, res.body.code)
    return
  }
  banner.value = ''
  agents.value = res.body.data.agents
}

function selectAgent(row: AgentRow) {
  creating.value = false
  confirming.value = false
  selected.value = {
    ...row,
    toolPolicy: { mode: row.toolPolicy.mode || 'inherit', names: [...(row.toolPolicy.names || [])] },
  }
  namesText.value = (row.toolPolicy.names || []).join(', ')
}

function closeEditor() {
  selected.value = null
  creating.value = false
  confirming.value = false
}

function startCustom() {
  creating.value = true
  confirming.value = false
  selected.value = {
    id: '',
    defaultId: '',
    source: 'custom',
    overridden: false,
    name: '',
    description: '',
    spec: '',
    modelRef: '',
    toolPolicy: { mode: 'inherit', names: [] },
    visibility: 'private',
  }
  namesText.value = ''
}

function policyFromForm(): ToolPolicy {
  const mode = selected.value?.toolPolicy.mode || 'inherit'
  const names = namesText.value.split(',').map((s) => s.trim()).filter(Boolean)
  return { mode, names: mode === 'allow' || mode === 'exclude' ? names : [] }
}

// 新建撞名要硬拦：服务端对「与内置同名」会建一份 override，并用请求里的空说明/空规格覆盖内置那份，
// 用户看到的是一具空壳；而「编辑内置」本来就走左侧选中它（PUT），不需要从新建进。
// 两侧都要查——root 与 subagent 是同一个名字空间的不同视图，撞另一侧同样会被服务端当同类处理。
async function nameTaken(name: string): Promise<boolean> {
  if (agents.value.some((a) => a.name === name)) return true
  const other = tab.value === 'root' ? 'subagent' : 'root'
  const res = await api<{ agents: AgentRow[] }>('GET', `/api/tenants/${tenant.value.id}/agents?kind=${other}`)
  return res.body.code === 0 && !!res.body.data?.agents.some((a) => a.name === name)
}

async function inferKind(name: string): Promise<string> {
  const other = tab.value === 'root' ? 'subagent' : 'root'
  const res = await api<{ agents: AgentRow[] }>('GET', `/api/tenants/${tenant.value.id}/agents?kind=${other}`)
  if (res.body.code !== 0 || !res.body.data) return tab.value
  return res.body.data.agents.some((a) => a.name === name) ? 'both' : tab.value
}

async function saveAgent() {
  const row = selected.value
  if (!row) return
  busy.value = true
  banner.value = ''
  try {
    if (creating.value) {
      const name = row.name.trim()
      if (!name) {
        show(0, '请填写助手名字', 1)
        return
      }
      if (await nameTaken(name)) {
        show(0, `「${name}」已经是内置或已有助手，要改它请在左侧选中后编辑`, 1)
        return
      }
    }
    const toolPolicy = policyFromForm()
    const fields = {
      name: row.name,
      description: row.description,
      spec: row.spec,
      modelRef: row.modelRef,
      toolPolicy,
      visibility: row.visibility || 'private',
    }
    if (row.source === 'default' || creating.value || !row.id) {
      const kind = row.source === 'default' ? await inferKind(row.name) : tab.value
      const res = await api<{ agent: AgentRow }>('POST', `/api/tenants/${tenant.value.id}/agents`, { ...fields, kind })
      if (res.body.code !== 0) {
        show(res.status, res.body.message, res.body.code)
        return
      }
    } else {
      const res = await api<{ agent: AgentRow }>('PUT', `/api/tenants/${tenant.value.id}/agents/${row.id}`, fields)
      if (res.body.code !== 0) {
        show(res.status, res.body.message, res.body.code)
        return
      }
    }
    creating.value = false
    await loadAgents()
    const fresh = agents.value.find((a) => a.name === row.name)
    if (fresh) selectAgent(fresh)
    flash('已保存')
  } finally {
    busy.value = false
  }
}

async function removeAgent() {
  const row = selected.value
  if (!row?.id || row.source === 'default') return
  busy.value = true
  try {
    const res = await api<null>('DELETE', `/api/tenants/${tenant.value.id}/agents/${row.id}`)
    if (res.body.code !== 0) {
      show(res.status, res.body.message, res.body.code)
      return
    }
    selected.value = null
    confirming.value = false
    await loadAgents()
    flash(row.source === 'override' ? '已重置为默认' : '已删除')
  } finally {
    busy.value = false
  }
}

async function onImport(ev: Event) {
  const input = ev.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  const content = await file.text()
  busy.value = true
  try {
    const res = await api<unknown>('POST', `/api/tenants/${tenant.value.id}/agents/import`, {
      files: [{ name: file.name, content }],
    })
    if (res.body.code !== 0) {
      show(res.status, res.body.message, res.body.code)
      return
    }
    banner.value = ''
    await loadAgents()
    // 导入的默认可见性与手工新建一致（仅自己）；不写出来，用户会以为已经共享给团队。
    flash('已导入（默认仅自己可见，要共享请打开后改成团队可见）')
  } finally {
    busy.value = false
  }
}

const modelRef = ref('')
const network = ref(false)

// 密钥行（doc/48 C2）：value 一律是**用户新填的值**，空 = 不改动。
//
// 服务端回的是掩码 '••••'，那不是真值。以前它直接躺在输入框的 value 里，
// 用户一改就成了 '•••sk-xxx' 这种带占位符前缀的垃圾串——保存进去密钥当场失效，
// 而界面照样弹「已保存」。现在：输入框里**只放用户自己填的东西**，
// 服务端有没有这把钥匙用 hasValue 记，「留空」从此只有一种含义。
type SecretRow = {
  name: string
  value: string
  hasValue: boolean // 服务端那边这把密钥存在（值是掩码还是真值都算）
  removed: boolean // 标记删除（保存后生效）
}
const secretRows = ref<SecretRow[]>([])
const showSecret = ref(false)
const removeSecretName = ref('')
const originalSecrets = ref<string[]>([])
const mcpRows = ref<{ name: string; command: string; args: string; envText: string }[]>([])
const systemMcp = ref<McpItem[]>([])
const customMcp = ref<McpItem[]>([])

function envText(env: Record<string, string> | undefined): string {
  return Object.entries(env || {}).map(([k, v]) => k + '=' + v).join('\n')
}

function parseEnv(text: string): Record<string, string> | null {
  const out: Record<string, string> = {}
  for (const line of text.split('\n')) {
    const trimmed = line.trim()
    if (!trimmed) continue
    const i = trimmed.indexOf('=')
    if (i <= 0) return null
    out[trimmed.slice(0, i)] = trimmed.slice(i + 1)
  }
  return out
}

async function loadConfig() {
  if (!loggedIn.value) return
  const res = await api<{ config: RuntimeConfig }>('GET', `/api/tenants/${tenant.value.id}/runtime-config`)
  if (res.body.code !== 0 || !res.body.data) {
    show(res.status, res.body.message, res.body.code)
    return
  }
  const cfg = res.body.data.config
  savedConfig.value = cfg
  modelRef.value = cfg.modelRef || ''
  network.value = !!cfg.sandbox?.network
  const secrets = cfg.secrets || {}
  originalSecrets.value = Object.keys(secrets)
  // 服务端只回掩码 '••••'——那不是真值，不该躺在输入框里（见 SecretRow 的注释）。
  secretRows.value = Object.keys(secrets).sort().map((name) => ({
    name,
    value: '',
    hasValue: true,
    removed: false,
  }))
  mcpRows.value = Object.keys(cfg.mcpServers || {}).sort().map((name) => {
    const sc: McpServer = cfg.mcpServers[name]
    return { name, command: sc.command || '', args: (sc.args || []).join(' '), envText: envText(sc.env) }
  })
  banner.value = ''
}

function addSecret() {
  secretRows.value.push({ name: '', value: '', hasValue: false, removed: false })
}

function addMcp() {
  mcpRows.value.push({ name: '', command: '', args: '', envText: '' })
}

// 删一把密钥：先标记、**保存后才生效**，并要一次确认。
// 「移除」这个词听起来只是「从列表里拿掉」，可它删的是真密钥——所以改名 + 确认。
function askRemoveSecret(row: SecretRow) {
  removeSecretName.value = row.name
}

function cancelRemoveSecret() {
  removeSecretName.value = ''
}

function confirmRemoveSecret() {
  const row = secretRows.value.find((r) => r.name === removeSecretName.value)
  if (row) {
    row.removed = true
    row.value = ''
  }
  removeSecretName.value = ''
}

// 最近一次从服务端读到的完整配置（**已保存的值**）。
//
// 保存某张卡片时，其它卡片用这份「已保存的值」而不是「当前编辑中的值」——
// 否则在「模型」卡片点保存，会把「密钥」卡片里还没保存的编辑一起提交，
// 「每张卡片各有各的保存」就名存实亡了（用户只想存模型，密钥却被改了）。
//
// 它是 ref 而不是普通变量：组织级那两张卡片在模板里读它（显示已配置的那一份），
// 普通变量改了不会触发重渲染，保存完卡片还是旧的。
const savedConfig = ref<RuntimeConfig | null>(null)

// secretsPayload 把这张表拼成请求体里的 secrets。三条规则（doc/48 C2）：
//   ① 标记删除的 → ''（服务端 = 删掉这把）
//   ② 填了新值的 → 新值
//   ③ 没动过的（留空、但服务端有）→ '••••'（服务端认这个占位符 = 保留原值）
// 「留空」从此**只有一种含义：不改动**。之前它还兼着「删除」，一个状态两种含义最容易出事。
function secretsPayload(): Record<string, string> {
  const out: Record<string, string> = {}
  for (const row of secretRows.value) {
    const name = row.name.trim()
    if (!name) continue
    if (row.removed) {
      out[name] = ''
      continue
    }
    if (row.value) {
      out[name] = row.value
      continue
    }
    if (row.hasValue) out[name] = '••••'
  }
  // 表里没有的原有 key = 用户把那一行删掉或改名了 → 显式删掉（与服务端整体 PUT 的效果一致）。
  for (const name of originalSecrets.value) {
    if (!(name in out)) out[name] = ''
  }
  return out
}

// 名字空着、却填了值的行会被 secretsPayload 静默丢掉：用户点保存、横幅说「密钥已保存」，
// 刷新后这行没了。保存前先拦，让它当场说清楚。
function secretNameMissing(): boolean {
  return secretRows.value.some((row) => !row.name.trim() && row.value.trim() !== '')
}

// mcpPayload 拼 MCP 配置；环境写错（不是 KEY=VALUE）时返回 null，由调用方报错。
function mcpPayload(): Record<string, McpServer> | null {
  const out: Record<string, McpServer> = {}
  for (const row of mcpRows.value) {
    const name = row.name.trim()
    if (!name) continue
    const env = parseEnv(row.envText)
    if (!env) return null
    out[name] = {
      command: row.command.trim(),
      args: row.args.split(' ').map((s) => s.trim()).filter(Boolean),
      env,
    }
  }
  return out
}

// 三张卡片各有自己的保存（doc/48 C3）。原来整页只有一个「保存」，藏在最后一张卡片（MCP）里——
// 改个默认模型要点到页面最底才找得到；而「测试连接」紧挨着表单内容，用户理所当然以为它测的是
// **正在编辑的内容**，它其实测的是服务端已存的配置。
//
// 服务端是**整体 PUT**：只传自己那块会把别的块清空 → 每次保存都带上完整配置。
async function saveConfig(what: 'model' | 'secrets' | 'mcp') {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    if (what === 'secrets' && secretNameMissing()) {
      banner.value = '密钥名不能为空'
      return
    }
    const mcpServers = what === 'mcp' ? mcpPayload() : (savedConfig.value?.mcpServers ?? {})
    if (what === 'mcp' && !mcpServers) {
      banner.value = 'MCP 环境要写成 KEY=VALUE，一行一个'
      return
    }
    // 只提交**这张卡片**的编辑结果；其它块用服务端已保存的值原样带回
    // （secrets 里是掩码 '••••'，服务端认它 = 保留原值）。
    const body = {
      modelRef: what === 'model' ? modelRef.value.trim() : (savedConfig.value?.modelRef ?? ''),
      mcpServers: mcpServers ?? {},
      secrets: what === 'secrets' ? secretsPayload() : (savedConfig.value?.secrets ?? {}),
      sandbox: what === 'model' ? { network: network.value } : (savedConfig.value?.sandbox ?? { network: false }),
    }
    const res = await api<{ config: RuntimeConfig }>('PUT', `/api/tenants/${tenant.value.id}/runtime-config`, body)
    if (res.body.code !== 0) {
      show(res.status, res.body.message, res.body.code)
      return
    }
    // **不要整份 loadConfig()**：那会把用户在**其它卡片**里还没保存的编辑一起冲掉
    // （在「密钥」卡片点保存 → 「模型」卡片里刚填的模型被覆盖回旧值 = 用户白填了）。
    // 这里只更新「已保存值」里刚提交的那一块，编辑框保持原样。
    savedConfig.value = {
      ...((savedConfig.value ?? {}) as RuntimeConfig),
      ...(what === 'model' ? { modelRef: body.modelRef, sandbox: body.sandbox } : {}),
      ...(what === 'secrets' ? { secrets: body.secrets } : {}),
      ...(what === 'mcp' ? { mcpServers: body.mcpServers } : {}),
    }
    // 已标记删除的行：删除已经生效，把它从表里去掉（「撤销删除」在保存后已无意义——
    // 服务端那边已经是空值了，再撤销也回不来）。
    if (what === 'secrets') {
      secretRows.value = secretRows.value.filter((r) => !r.removed)
    }
    // **不再自动重测连接**：保存这个动作不该顺带拉起 MCP 子进程、也不该变慢。
    // 连接状态是探针结果，用户想看就点「测试已保存的配置」。
    flash(what === 'model' ? '模型已保存' : what === 'secrets' ? '密钥已保存' : 'MCP 已保存')
  } finally {
    busy.value = false
  }
}

// ===== 模型配置面（doc/109 第一包 M4；契约 tmp/109-tako-mem/契约-模型配置面.md）=====

// 组织级那两格只有主人和管理员能改（契约 §9）。成员看得到自己那三格（「我的模型」标签页）。
// 角色取 tenantState（活的）：成员页那边改了角色（rememberRole）之后，这一页也跟着变。
const isAdmin = computed(() => {
  const role = tenantState.value.role || tenant.value.role
  return role === 'owner' || role === 'admin'
})

// 「我的模型」：用户自己那三格 + 它们此刻生效的那一份。
const mySlots = ref<Record<ModelSlotName, ModelSlotView | null>>({
  agent: null,
  'memory.extract': null,
  embedding: null,
})
const myEffective = ref<Partial<Record<ModelSlotName, ModelSlotEffective>>>({})

async function loadMySlots() {
  if (!loggedIn.value) return
  const [views, eff] = await Promise.all([getMyModelSlots(), getMyEffectiveModelSlots()])
  if (!views.ok) {
    showSlotError(views.code, views.message)
    return
  }
  if (views.data) mySlots.value = views.data.slots
  if (!eff.ok) {
    showSlotError(eff.code, eff.message)
    return
  }
  if (eff.data) myEffective.value = eff.data.slots
  banner.value = ''
}

async function saveMySlot(slot: ModelSlotName, payload: ModelSlotWrite) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await putMyModelSlot(slot, payload)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadMySlots()
    flash('已保存')
  } finally {
    busy.value = false
  }
}

async function removeMySlot(slot: ModelSlotName) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await deleteMyModelSlot(slot)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadMySlots()
    flash('已删除')
  } finally {
    busy.value = false
  }
}

// 组织级的两格走 runtime-config 的**整份** PUT（契约 §7）。
// body 里只带被改的那一格：另一格**缺席** = 不动它（契约 §7 的兼容规矩——
// 「保存模型设置」那张老卡片也不带这两个键，免得顺手把配好的格抹掉）。
type OrgSlotKey = 'memoryExtract' | 'embedding'

function orgSlotView(key: OrgSlotKey): ModelSlotView | null {
  return savedConfig.value?.[key] ?? null
}

// 服务端的 PUT 回的是整份配置（跟 GET 同一个形状），新键在里面。
// 万一某一版后端没把新键回给前端，就用刚才送出去的内容拼一份出来——
// 不然保存成功了卡片却显示「未配置」，用户会以为没存上。
function orgSlotFallback(key: OrgSlotKey, payload: ModelSlotWrite): ModelSlotView {
  const prev = savedConfig.value?.[key]
  return {
    ref: payload.ref,
    baseUrl: payload.baseUrl ?? '',
    protocol: payload.protocol ?? '',
    // 密钥：给了空串 = 清掉了，指纹就没了；没给新值就沿用旧的指纹。
    keyFP: payload.apiKey === '' ? '' : prev?.keyFP ?? '',
  }
}

async function saveOrgSlot(key: OrgSlotKey, payload: ModelSlotWrite) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await api<{ config: RuntimeConfig }>('PUT', `/api/tenants/${tenant.value.id}/runtime-config`, {
      modelRef: savedConfig.value?.modelRef ?? '',
      mcpServers: savedConfig.value?.mcpServers ?? {},
      secrets: savedConfig.value?.secrets ?? {},
      sandbox: savedConfig.value?.sandbox ?? { network: false },
      [key]: payload,
    })
    if (res.body.code !== 0) {
      showSlotError(res.body.code, res.body.message)
      return
    }
    const cur: RuntimeConfig = savedConfig.value ?? {
      modelRef: '',
      mcpServers: {},
      secrets: {},
      sandbox: { network: false },
    }
    const next = res.body.data?.config?.[key] ?? orgSlotFallback(key, payload)
    savedConfig.value = key === 'memoryExtract' ? { ...cur, memoryExtract: next } : { ...cur, embedding: next }
    flash('已保存')
  } finally {
    busy.value = false
  }
}

// 清掉组织级的一格：body 里给 null = 清空这一格（契约 §7）。
async function removeOrgSlot(key: OrgSlotKey) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await api<{ config: RuntimeConfig }>('PUT', `/api/tenants/${tenant.value.id}/runtime-config`, {
      modelRef: savedConfig.value?.modelRef ?? '',
      mcpServers: savedConfig.value?.mcpServers ?? {},
      secrets: savedConfig.value?.secrets ?? {},
      sandbox: savedConfig.value?.sandbox ?? { network: false },
      [key]: null,
    })
    if (res.body.code !== 0) {
      showSlotError(res.body.code, res.body.message)
      return
    }
    const cur: RuntimeConfig = savedConfig.value ?? {
      modelRef: '',
      mcpServers: {},
      secrets: {},
      sandbox: { network: false },
    }
    savedConfig.value = key === 'memoryExtract' ? { ...cur, memoryExtract: null } : { ...cur, embedding: null }
    flash('已删除')
  } finally {
    busy.value = false
  }
}

async function testMcp() {
  busy.value = true
  try {
    const res = await api<{ system: McpItem[]; custom: McpItem[] }>('GET', `/api/tenants/${tenant.value.id}/mcp-status`)
    if (res.body.code !== 0 || !res.body.data) {
      show(res.status, res.body.message, res.body.code)
      systemMcp.value = []
      customMcp.value = []
      return
    }
    banner.value = ''
    systemMcp.value = res.body.data.system || []
    customMcp.value = res.body.data.custom || []
  } finally {
    busy.value = false
  }
}

function stateClass(state: string, custom: boolean): string {
  if (state === 'degraded') return 'st-warn'
  if (state === 'failed') return 'st-bad'
  if (state === 'connected') return 'st-ok'
  if (custom && state !== 'connected') return 'st-bad'
  return 'st-muted'
}

// ===== 模型供应商页（doc/111 M7）=====

// 级联与卡片共用的目录（共享装载）。
const catalogRef = providerCatalog()

// 租户已配置的供应商（admin 才拉得到；成员走 catalog 的 enabled 列表）。
const tenantProviders = ref<Record<string, TenantProviderView>>({})
// 每家的编辑态：key 输入框（空 = 保留）、地址、启用、清 key 勾选。
type ProviderEdit = { apiKey: string; baseUrl: string; enabled: boolean; clearKey: boolean }
const providerEdits = ref<Record<string, ProviderEdit>>({})

// 网络工具块。
const webTools = ref<WebToolsView | null>(null)
const webToolsEdit = ref({ apiKey: '', baseUrl: '', clearKey: false })

// 卡片排序：已配置的在前（按 providerId），其余按目录顺序。
const providerCards = computed(() => {
  const list = catalogRef.value?.providers ?? []
  const configured = list.filter((p) => tenantProviders.value[p.id])
  const rest = list.filter((p) => !tenantProviders.value[p.id])
  return [...configured, ...rest]
})

function providerEdit(id: string): ProviderEdit {
  if (!providerEdits.value[id]) {
    const saved = tenantProviders.value[id]
    providerEdits.value[id] = {
      apiKey: '',
      baseUrl: saved?.baseUrl ?? '',
      enabled: saved?.enabled ?? true,
      clearKey: false,
    }
  }
  return providerEdits.value[id]
}

// logo 是目录给的内联名（doc/111 M1）；第一版用 emoji 兜底映射，不引图标库。
function providerLogo(logo?: string): string {
  switch (logo) {
    case 'deepseek': return '🐋'
    case 'volcengine': return '🌋'
    case 'mimo': return '📱'
    case 'zhipu': return '🧠'
    case 'opencode': return '🔀'
    default: return '🔌'
  }
}

function entryLabel(entry?: string): string {
  switch (entry) {
    case 'coding-plan': return 'Coding Plan'
    case 'agent-plan': return 'Agent Plan'
    case 'relay': return '转发'
    default: return ''
  }
}

async function loadProvidersPage() {
  if (!loggedIn.value) return
  await loadProviderCatalog(tenant.value.id, true)
  if (!isAdmin.value) return
  const [list, wt] = await Promise.all([listTenantProviders(tenant.value.id), getWebTools(tenant.value.id)])
  if (!list.ok) {
    showSlotError(list.code, list.message)
    return
  }
  const map: Record<string, TenantProviderView> = {}
  for (const row of list.data?.providers ?? []) map[row.providerId] = row
  tenantProviders.value = map
  // 编辑态跟着真源重建（保存后回显新值；没保存的输入丢掉——与槽位卡同口径）。
  providerEdits.value = {}
  if (!wt.ok) {
    showSlotError(wt.code, wt.message)
    return
  }
  webTools.value = wt.data ?? null
  webToolsEdit.value = { apiKey: '', baseUrl: wt.data?.baseUrl ?? '', clearKey: false }
  banner.value = ''
  await loadGateway()
}

async function saveProvider(id: string) {
  if (busy.value) return
  const edit = providerEdit(id)
  busy.value = true
  banner.value = ''
  try {
    const body: { apiKey?: string; baseUrl?: string; enabled?: boolean } = {
      baseUrl: edit.baseUrl.trim(),
      enabled: edit.enabled,
    }
    if (edit.clearKey) body.apiKey = ''
    else if (edit.apiKey.trim()) body.apiKey = edit.apiKey.trim()
    const res = await putTenantProvider(tenant.value.id, id, body)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadProvidersPage()
    flash('已保存')
  } finally {
    busy.value = false
  }
}

async function removeProvider(id: string) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await deleteTenantProvider(tenant.value.id, id)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadProvidersPage()
    flash('已删除')
  } finally {
    busy.value = false
  }
}

async function saveWebTools() {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const body: { vendor: string; baseUrl: string; apiKey?: string } = {
      vendor: 'deepseek',
      baseUrl: webToolsEdit.value.baseUrl.trim(),
    }
    if (webToolsEdit.value.clearKey) body.apiKey = ''
    else if (webToolsEdit.value.apiKey.trim()) body.apiKey = webToolsEdit.value.apiKey.trim()
    const res = await putWebTools(tenant.value.id, body)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadProvidersPage()
    flash('已保存')
  } finally {
    busy.value = false
  }
}

// ===== LLM 网关（doc/112 M6）=====

const gateway = ref<GatewayView | null>(null)
const gatewayEdit = ref({ baseUrl: '', adminToken: '', enabled: true, clearToken: false })
const gatewayKeys = ref<GatewayKeyView[]>([])
const gatewayUsage = ref<GatewayUsageRow[]>([])
const gatewayUsageLoaded = ref(false)

// 网关块与供应商块同页装载（admin 才拉得到；成员看不到这个 tab）。
async function loadGateway() {
  if (!loggedIn.value || !isAdmin.value) return
  const [gw, keys] = await Promise.all([getGateway(tenant.value.id), listGatewayKeys(tenant.value.id)])
  if (!gw.ok) {
    showSlotError(gw.code, gw.message)
    return
  }
  gateway.value = gw.data ?? null
  gatewayEdit.value = {
    baseUrl: gw.data?.baseUrl ?? '',
    adminToken: '',
    enabled: gw.data?.enabled ?? true,
    clearToken: false,
  }
  if (!keys.ok) {
    showSlotError(keys.code, keys.message)
    return
  }
  gatewayKeys.value = keys.data?.keys ?? []
  gatewayUsageLoaded.value = false
}

async function saveGateway() {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const body: { baseUrl?: string; adminToken?: string; enabled?: boolean } = {
      baseUrl: gatewayEdit.value.baseUrl.trim(),
      enabled: gatewayEdit.value.enabled,
    }
    if (gatewayEdit.value.clearToken) body.adminToken = ''
    else if (gatewayEdit.value.adminToken.trim()) body.adminToken = gatewayEdit.value.adminToken.trim()
    const res = await putGateway(tenant.value.id, body)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadGateway()
    flash('已保存')
  } finally {
    busy.value = false
  }
}

// 改额度：行内编辑（budgetEdit[userId]），保存走 PUT keys/:userId。
const gatewayBudgetEdit = ref<Record<string, { maxLimit: string; resetDuration: string }>>({})

function budgetEditFor(row: GatewayKeyView): { maxLimit: string; resetDuration: string } {
  if (!gatewayBudgetEdit.value[row.userId]) {
    gatewayBudgetEdit.value[row.userId] = {
      maxLimit: row.budgetMax > 0 ? String(row.budgetMax) : '',
      resetDuration: row.resetDuration || '1d',
    }
  }
  return gatewayBudgetEdit.value[row.userId]
}

async function saveGatewayKeyBudget(row: GatewayKeyView) {
  if (busy.value) return
  const edit = budgetEditFor(row)
  const maxLimit = Number(edit.maxLimit)
  if (!maxLimit || maxLimit <= 0) {
    banner.value = '预算上限要是大于 0 的数字（美元）'
    return
  }
  busy.value = true
  banner.value = ''
  try {
    const res = await putGatewayKey(tenant.value.id, row.userId, {
      budget: { maxLimit, resetDuration: edit.resetDuration },
    })
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadGateway()
    flash('已保存')
  } finally {
    busy.value = false
  }
}

async function toggleGatewayKey(row: GatewayKeyView) {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await putGatewayKey(tenant.value.id, row.userId, { disable: row.status !== 'disabled' })
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    await loadGateway()
    flash(row.status !== 'disabled' ? '已禁用（格子保留，调用会被网关拒）' : '已启用')
  } finally {
    busy.value = false
  }
}

async function loadGatewayUsage() {
  if (busy.value) return
  busy.value = true
  banner.value = ''
  try {
    const res = await getGatewayUsage(tenant.value.id)
    if (!res.ok) {
      showSlotError(res.code, res.message)
      return
    }
    gatewayUsage.value = res.data?.rows ?? []
    gatewayUsageLoaded.value = true
  } finally {
    busy.value = false
  }
}

async function reload() {
  if (props.page === 'agents') await loadAgents()
  else if (teamSub.value === 'settings') {
    await loadConfig()
    await testMcp()
    await loadProviderCatalog(tenant.value.id)
  } else if (teamSub.value === 'mine') {
    await loadProviderCatalog(tenant.value.id)
    await loadMySlots()
  } else if (teamSub.value === 'providers') {
    await loadProvidersPage()
  }
}

watch(tab, () => {
  selected.value = null
  creating.value = false
  confirming.value = false
  void loadAgents()
})

watch(() => props.page, () => {
  banner.value = ''
  if (loggedIn.value) void reload()
})

watch(teamSub, () => {
  banner.value = ''
  if (props.page === 'team' && loggedIn.value && teamSub.value === 'settings') void reload()
  else if (props.page === 'team' && loggedIn.value && teamSub.value === 'mine') void reload()
  else if (props.page === 'team' && loggedIn.value && teamSub.value === 'providers') void loadProvidersPage()
})

// 登录态是**探测**出来的（cookie 会话，JS 读不到票）：这一页挂载的时候往往还没探测完，
// 那一刻 loggedIn 还是 false，onMounted 里那次 reload() 就落空了——
// 直接打开「团队」这一页（刷新、或者上次就停在团队页）会看到一片空白，什么都不加载。
// 探测完（false → true 那一拍）补一次装载。
watch(loggedIn, (on) => {
  if (!on) return
  banner.value = ''
  void reload()
})

onMounted(() => {
  if (loggedIn.value) void reload()
})
</script>

<template>
  <section class="cfg">
    <form v-if="!loggedIn" class="card login" @submit.prevent="login">
      <h2>登录后配置这个工作区</h2>
      <label>邮箱或用户名<input v-model="account" type="text" name="identifier" autocomplete="username" required /></label>
      <label>密码
        <span class="secret">
          <input v-model="password" :type="showPassword ? 'text' : 'password'" autocomplete="current-password" required />
          <button type="button" class="text" @click="showPassword = !showPassword">{{ showPassword ? '隐藏' : '显示' }}</button>
        </span>
      </label>
      <button type="submit" class="primary" :disabled="busy">{{ busy ? '正在登录…' : '登录' }}</button>
      <p v-if="banner" class="banner">{{ banner }}</p>
    </form>

    <template v-else>
      <header class="page-head">
        <div>
          <p class="kicker">{{ page === 'agents' ? '助手' : '团队' }}</p>
          <h2>{{ page === 'agents' ? '这个工作区能调用的助手' : (teamSub === 'members' ? '成员和邀请' : (teamSub === 'mine' ? '我的模型' : (teamSub === 'providers' ? '模型供应商' : '模型、密钥和 MCP'))) }}</h2>
        </div>
        <p v-if="note" class="toast" role="status">{{ note }}</p>
      </header>
      <div v-if="page === 'team'" class="tabs subnav" role="tablist">
        <button type="button" role="tab" :class="{ on: teamSub === 'settings' }" :aria-selected="teamSub === 'settings'" @click="teamSub = 'settings'">设置</button>
        <button type="button" role="tab" :class="{ on: teamSub === 'mine' }" :aria-selected="teamSub === 'mine'" @click="teamSub = 'mine'">我的模型</button>
        <button v-if="isAdmin" type="button" role="tab" :class="{ on: teamSub === 'providers' }" :aria-selected="teamSub === 'providers'" @click="teamSub = 'providers'">模型供应商</button>
        <button type="button" role="tab" :class="{ on: teamSub === 'members' }" :aria-selected="teamSub === 'members'" @click="teamSub = 'members'">成员</button>
      </div>
      <p v-if="banner" class="banner" role="alert">{{ banner }}</p>

      <div v-if="page === 'agents'" class="split">
        <div class="pane">
          <div class="row">
            <div class="tabs" role="tablist">
              <button type="button" role="tab" :class="{ on: tab === 'root' }" :aria-selected="tab === 'root'" @click="tab = 'root'">对话助手</button>
              <button type="button" role="tab" :class="{ on: tab === 'subagent' }" :aria-selected="tab === 'subagent'" @click="tab = 'subagent'">子代理</button>
            </div>
            <button type="button" @click="startCustom">新建</button>
            <label class="file">导入 Markdown<input type="file" accept=".md,text/markdown" hidden @change="onImport" /></label>
          </div>
          <p v-if="!agents.length" class="muted">这一栏还没有助手。</p>
          <ul class="list">
            <li v-for="a in agents" :key="a.source + ':' + a.name + ':' + a.id">
              <button
                type="button"
                class="item"
                :class="{ on: !creating && selected?.name === a.name && selected?.source === a.source }"
                @click="selectAgent(a)"
              >
                <span class="item-title">
                  <strong>{{ a.name }}</strong>
                  <span class="badge">{{ sourceLabel(a.source) }}</span>
                </span>
                <span v-if="a.description" class="desc">{{ a.description }}</span>
                <span class="muted">{{ a.modelRef || '继承模型' }} · {{ policyLine(a.toolPolicy) }}</span>
              </button>
            </li>
          </ul>
        </div>

        <form v-if="selected" class="pane editor" @submit.prevent="saveAgent">
          <div class="row spread">
            <h3>{{ creating ? '新建自定义助手' : selected.name }}</h3>
            <button type="button" class="text" @click="closeEditor">收起</button>
          </div>
          <div class="fields">
            <label>名字<input v-model="selected.name" maxlength="64" :disabled="selected.source === 'default' || selected.source === 'override'" required /></label>
            <label>说明<textarea v-model="selected.description" rows="3"></textarea></label>
            <label>模型<input v-model="selected.modelRef" placeholder="留空则继承工作区模型" /></label>
            <label>可见性
              <select v-model="selected.visibility">
                <option value="private">仅自己</option>
                <option value="tenant">团队可见</option>
              </select>
            </label>
            <label>工具
              <select v-model="selected.toolPolicy.mode">
                <option value="inherit">继承</option>
                <option value="allow">只允许列出的</option>
                <option value="exclude">排除列出的</option>
                <option value="none">不用工具</option>
              </select>
            </label>
            <label v-if="selected.toolPolicy.mode === 'allow' || selected.toolPolicy.mode === 'exclude'">工具名<textarea v-model="namesText" rows="2" placeholder="用逗号分开"></textarea></label>
          </div>
          <label>规格<textarea v-model="selected.spec" rows="16" class="spec-area"></textarea></label>
          <div class="row">
            <button type="submit" class="primary" :disabled="busy">{{ selected.source === 'default' ? '保存为覆盖' : (busy ? '正在保存…' : '保存') }}</button>
            <template v-if="selected.source === 'override' || (selected.source === 'custom' && selected.id)">
              <button v-if="!confirming" type="button" :disabled="busy" @click="confirming = true">{{ selected.source === 'override' ? '重置' : '删除' }}</button>
              <span v-else class="confirm">
                {{ selected.source === 'override' ? '重置会丢掉这份覆盖。' : '删除后这份自定义助手就没了。' }}
                <button type="button" class="danger" :disabled="busy" @click="removeAgent">确认</button>
                <button type="button" :disabled="busy" @click="confirming = false">取消</button>
              </span>
            </template>
          </div>
          <p v-if="selected.source === 'default'" class="muted">默认助手不能直接改。保存会复制成一份覆盖。</p>
        </form>
        <div v-else class="pane placeholder">
          <p>从左边选一个助手，或新建一个自定义助手。</p>
        </div>
      </div>

      <MembersView v-else-if="teamSub === 'members'" />

      <!-- 「我的模型」：全体成员可见。它只改用户自己那一份，不动组织配置。 -->
      <div v-else-if="teamSub === 'mine'" class="stack">
        <p class="muted">
          只影响你自己在「{{ tenant.name || '这个工作区' }}」里的会话与记忆。组织配置的模型对所有成员有效——
          你填的会盖在上面。
        </p>
        <ModelSlotCard
          v-for="slotName in SLOT_ORDER"
          :key="slotName"
          :slot-name="slotName"
          :title="SLOT_META[slotName].title"
          :view="mySlots[slotName]"
          :effective="myEffective[slotName] ?? null"
          :busy="busy"
          :catalog="catalogRef?.providers ?? null"
          @save="saveMySlot(slotName, $event)"
          @remove="removeMySlot(slotName)"
        />
      </div>

      <!-- 「模型供应商」（doc/111 M7）：admin-only。目录卡片流 + 网络工具块。 -->
      <div v-else-if="teamSub === 'providers'" class="stack">
        <p class="muted">
          按目录模板给这个工作区配模型供应商：填 key 启用后，成员在「我的模型」里按
          「供应商 → 模型 → 档位」级联选择，key 由这里统一出。密钥只回指纹，永不回显明文。
        </p>

        <section class="card">
          <h3>网络工具（web_search / web_fetch）</h3>
          <p class="muted">
            搜索与抓取固定走 DeepSeek，与 LLM 用哪家套餐无关——换 LLM 供应商不影响这里。
            解析顺序：这里配的 key ＞ 引擎环境变量 DEEPSEEK_WEB_API_KEY ＞ 引擎的 DEEPSEEK_API_KEY。
          </p>
          <div class="fields">
            <label>厂商
              <input value="deepseek" disabled />
            </label>
            <label>自定义地址
              <input v-model="webToolsEdit.baseUrl" placeholder="留空用 DeepSeek 默认地址" />
            </label>
            <label>密钥
              <input
                v-model="webToolsEdit.apiKey"
                type="password"
                :placeholder="webTools?.keyFP ? `已保存（${webTools.keyFP}，留空则不改动）` : '填入 DeepSeek Search/Fetch 的 key'"
                :disabled="webToolsEdit.clearKey"
                autocomplete="off"
              />
            </label>
          </div>
          <label v-if="webTools?.keyFP" class="check">
            <input v-model="webToolsEdit.clearKey" type="checkbox" @change="webToolsEdit.clearKey && (webToolsEdit.apiKey = '')" />清掉已保存的密钥
          </label>
          <div class="row">
            <button type="button" class="primary" :disabled="busy" @click="saveWebTools">{{ busy ? '正在保存…' : '保存网络工具' }}</button>
          </div>
        </section>

        <section class="card provider-card">
          <div class="row spread">
            <h3><span class="logo">🛡️</span> LLM 网关（虚拟 key 分发）</h3>
            <span v-if="gateway" class="badge">{{ gateway.enabled ? '已启用' : '已停用' }}</span>
          </div>
          <p class="muted">
            组织把真实 key 放进网关（Bifrost 自带 UI 登记），这里配网关地址与管理凭证；
            给成员代配时后端调网关开虚拟 key 写进成员三格——成员什么都不用填，用量按 key 对账。
          </p>
          <div class="fields">
            <label>网关地址
              <input v-model="gatewayEdit.baseUrl" placeholder="http://127.0.0.1:8080" />
            </label>
            <label>管理凭证（setup token）
              <input
                v-model="gatewayEdit.adminToken"
                type="password"
                :placeholder="gateway?.tokenFP ? `已保存（${gateway.tokenFP}，留空则不改动）` : 'Bifrost 的 setup token'"
                :disabled="gatewayEdit.clearToken"
                autocomplete="off"
              />
            </label>
          </div>
          <div class="row">
            <label class="check"><input v-model="gatewayEdit.enabled" type="checkbox" />启用网关代配与对账</label>
            <label v-if="gateway?.tokenFP" class="check">
              <input v-model="gatewayEdit.clearToken" type="checkbox" @change="gatewayEdit.clearToken && (gatewayEdit.adminToken = '')" />清掉已保存的凭证
            </label>
            <span class="spacer" />
            <button type="button" class="primary" :disabled="busy" @click="saveGateway">{{ busy ? '正在保存…' : '保存网关连接' }}</button>
          </div>
          <p v-if="gateway" class="muted small">保存时会真调一次网关 /health 与管理面只读接口做连通校验，不通不落库（121014）。</p>

          <template v-if="gatewayKeys.length">
            <h4 class="gw-sub">代配的虚拟 key</h4>
            <table class="gw-table">
              <thead>
                <tr><th>成员</th><th>keyFP</th><th>额度（美元/周期）</th><th>状态</th><th>网关已用（美元）</th><th></th></tr>
              </thead>
              <tbody>
                <tr v-for="row in gatewayKeys" :key="row.userId">
                  <td class="mono">{{ row.userId }}</td>
                  <td class="mono">{{ row.keyFP }}</td>
                  <td>
                    <span class="budget-edit">
                      <input v-model="budgetEditFor(row).maxLimit" class="budget-input" placeholder="5" />
                      <select v-model="budgetEditFor(row).resetDuration" class="budget-select">
                        <option value="30s">30s</option><option value="5m">5m</option><option value="1h">1h</option>
                        <option value="1d">1d</option><option value="1w">1w</option><option value="1M">1M</option><option value="1Q">1Q</option>
                      </select>
                      <button type="button" :disabled="busy" @click="saveGatewayKeyBudget(row)">存</button>
                    </span>
                  </td>
                  <td><span :class="row.status === 'disabled' ? 'st-bad' : 'st-ok'">{{ row.status }}</span></td>
                  <td class="mono">{{ row.usageCost.toFixed(6) }}</td>
                  <td>
                    <button type="button" :disabled="busy" @click="toggleGatewayKey(row)">
                      {{ row.status === 'disabled' ? '启用' : '禁用' }}
                    </button>
                  </td>
                </tr>
              </tbody>
            </table>
          </template>

          <div class="row" style="margin-top: 0.5rem">
            <h4 class="gw-sub" style="margin: 0">用量对账（网关 vs 本地）</h4>
            <span class="spacer" />
            <button type="button" :disabled="busy" @click="loadGatewayUsage">{{ gatewayUsageLoaded ? '刷新对账' : '拉取对账' }}</button>
          </div>
          <p v-if="gatewayUsageLoaded && !gatewayUsage.length" class="muted">还没有代配的 VK，没有对账行。</p>
          <table v-if="gatewayUsage.length" class="gw-table">
            <thead>
              <tr><th>成员</th><th>keyFP</th><th>网关 tokens</th><th>网关花费（美元）</th><th>本地 tokens</th><th>差值</th></tr>
            </thead>
            <tbody>
              <tr v-for="row in gatewayUsage" :key="row.userId">
                <td class="mono">{{ row.userId }}</td>
                <td class="mono">{{ row.keyFP }}</td>
                <td class="mono">{{ row.gateway.total }}（{{ row.gateway.calls }} 次）</td>
                <td class="mono">{{ row.gateway.cost.toFixed(6) }}</td>
                <td class="mono">{{ row.local.total }}（{{ row.local.calls }} 次）</td>
                <td class="mono" :class="{ 'st-warn': row.delta.total !== 0 }">{{ row.delta.total }}</td>
              </tr>
            </tbody>
          </table>
          <p v-if="gatewayUsage.length" class="muted small">
            差值 = 网关 − 本地。缓存命中、重试与网关侧非 chat 调用（如 embeddings 经网关）都会让两边不等——差值稳定不为零时要查原因，不是「一定谁错了」。
          </p>
        </section>

        <section v-for="p in providerCards" :key="p.id" class="card provider-card">
          <div class="row spread">
            <h3>
              <span class="logo">{{ providerLogo(p.logo) }}</span>
              {{ p.name }}
              <span v-if="entryLabel(p.entry)" class="badge">{{ entryLabel(p.entry) }}</span>
              <span v-if="!p.verified" class="badge muted-badge">未实测</span>
            </h3>
            <a v-if="p.keyManagementUrl" class="keylink" :href="p.keyManagementUrl" target="_blank" rel="noreferrer">去拿 key ↗</a>
          </div>
          <p class="muted small">{{ p.id }} · {{ p.protocol }} · {{ p.baseURL }}</p>
          <div class="fields">
            <label>密钥
              <input
                v-model="providerEdit(p.id).apiKey"
                type="password"
                :placeholder="tenantProviders[p.id]?.keyFP ? `已保存（${tenantProviders[p.id].keyFP}，留空则不改动）` : '填入这家供应商的 key'"
                :disabled="providerEdit(p.id).clearKey"
                autocomplete="off"
              />
            </label>
            <label>自定义地址
              <input v-model="providerEdit(p.id).baseUrl" :placeholder="`留空用默认地址`" />
            </label>
          </div>
          <div class="row">
            <label class="check"><input v-model="providerEdit(p.id).enabled" type="checkbox" />启用这家供应商</label>
            <label v-if="tenantProviders[p.id]?.keyFP" class="check">
              <input v-model="providerEdit(p.id).clearKey" type="checkbox" @change="providerEdit(p.id).clearKey && (providerEdit(p.id).apiKey = '')" />清掉 key
            </label>
            <span class="spacer" />
            <button v-if="tenantProviders[p.id]" type="button" class="danger" :disabled="busy" @click="removeProvider(p.id)">删除配置</button>
            <button type="button" class="primary" :disabled="busy" @click="saveProvider(p.id)">{{ busy ? '正在保存…' : '保存' }}</button>
          </div>
        </section>
      </div>

      <template v-else>
        <!-- 三张卡片各有自己的保存（doc/48 C3）。原来整页只有一个「保存」按钮，
             藏在最后一张卡片（MCP）底部——改个默认模型要点到页面最底才找得到。 -->
        <form class="stack" @submit.prevent="saveConfig('model')">
          <section class="card">
            <h3>模型</h3>
            <label>默认模型<input v-model="modelRef" placeholder="deepseek/deepseek-v4-flash" /></label>
            <label class="check"><input v-model="network" type="checkbox" />沙箱允许出网</label>
            <div class="row">
              <button type="submit" class="primary" :disabled="busy">{{ busy ? '正在保存…' : '保存模型设置' }}</button>
            </div>
          </section>
        </form>

        <!-- 组织级的两格（契约 §7）：主人和管理员可见，对所有成员生效。
             「主模型」这一格沿用上面那张老卡片（runtime-config 的 modelRef），这里不重复一份。 -->
        <div v-if="isAdmin" class="stack">
          <p class="muted">
            组织级的两格对所有成员生效；成员自己填的那一份会盖在上面。改地址不用重填密钥——
            密钥框留空就是不改那把钥匙。
          </p>
          <ModelSlotCard
            slot-name="memory.extract"
            :title="SLOT_META['memory.extract'].title"
            :view="orgSlotView('memoryExtract')"
            :busy="busy"
            :catalog="catalogRef?.providers ?? null"
            @save="saveOrgSlot('memoryExtract', $event)"
            @remove="removeOrgSlot('memoryExtract')"
          />
          <ModelSlotCard
            slot-name="embedding"
            :title="SLOT_META.embedding.title"
            :view="orgSlotView('embedding')"
            :busy="busy"
            :catalog="catalogRef?.providers ?? null"
            @save="saveOrgSlot('embedding', $event)"
            @remove="removeOrgSlot('embedding')"
          />
        </div>

        <form class="stack" @submit.prevent="saveConfig('secrets')">
          <section class="card">
            <h3>密钥</h3>
            <p class="muted">
              留空表示不改这把钥匙。要换值就填新值；要删就点「删除这把密钥」——标记后保存才生效。
            </p>
            <div v-for="(row, i) in secretRows" :key="'s' + i" class="pair" :class="{ removed: row.removed }">
              <input v-model="row.name" aria-label="密钥名" placeholder="DEEPSEEK_API_KEY" :disabled="row.removed" />
              <span class="secret">
                <input
                  v-model="row.value"
                  :type="showSecret ? 'text' : 'password'"
                  aria-label="密钥值"
                  :placeholder="row.hasValue ? '已保存（留空则不改动）' : '填入密钥值'"
                  :disabled="row.removed"
                  autocomplete="off"
                />
                <button type="button" class="text" @click="showSecret = !showSecret">{{ showSecret ? '隐藏' : '显示' }}</button>
              </span>
              <button v-if="!row.removed" type="button" @click="askRemoveSecret(row)">删除这把密钥</button>
              <button v-else type="button" @click="row.removed = false">撤销删除</button>
            </div>
            <div class="row">
              <button type="button" @click="addSecret">加一把密钥</button>
              <button type="submit" class="primary" :disabled="busy">{{ busy ? '正在保存…' : '保存密钥' }}</button>
            </div>
          </section>
        </form>

        <form class="stack" @submit.prevent="saveConfig('mcp')">
          <section class="card">
            <div class="row spread">
              <h3>自定义 MCP</h3>
              <!-- 「测试连接」测的是**服务端已存的配置**，不是正在编辑的内容——
                   名字里写清楚，免得用户以为测的是自己刚改的东西。 -->
              <button type="button" :disabled="busy" @click="testMcp">测试已保存的配置</button>
            </div>
            <p v-if="!mcpRows.length" class="muted">还没有自定义 MCP。</p>
            <div v-for="(row, i) in mcpRows" :key="'m' + i" class="mcp">
              <div class="row spread">
                <strong>{{ row.name || '未命名' }}</strong>
                <button type="button" @click="mcpRows.splice(i, 1)">移除</button>
              </div>
              <div class="fields">
                <label>短名<input v-model="row.name" placeholder="短名" /></label>
                <label>命令<input v-model="row.command" placeholder="command" /></label>
              </div>
              <label>参数<input v-model="row.args" placeholder="args，空格分开" /></label>
              <label>环境<textarea v-model="row.envText" rows="3" placeholder="KEY=secret://DEEPSEEK_API_KEY"></textarea></label>
            </div>
            <div class="row">
              <button type="button" @click="addMcp">加一台 MCP</button>
              <button type="submit" class="primary" :disabled="busy">{{ busy ? '正在保存…' : '保存 MCP' }}</button>
            </div>
          </section>
        </form>

        <section class="card">
          <h3>连接状态</h3>
          <h4>系统 MCP</h4>
          <p v-if="!systemMcp.length" class="muted">没有系统 MCP</p>
          <ul class="status">
            <li v-for="it in systemMcp" :key="'sys' + it.name">
              <span :class="stateClass(it.state, false)">{{ it.state }}</span>
              <strong>{{ it.name }}</strong>
              <span v-if="it.reason" class="muted">{{ it.reason }}</span>
            </li>
          </ul>
          <h4>自定义 MCP</h4>
          <p v-if="!customMcp.length" class="muted">没有自定义 MCP</p>
          <ul class="status">
            <li v-for="it in customMcp" :key="'cus' + it.name">
              <span :class="stateClass(it.state, true)">{{ it.state }}</span>
              <strong>{{ it.name }}</strong>
              <span v-if="it.tools.length" class="muted">工具 {{ it.tools.join('、') }}</span>
              <span v-if="it.reason" class="muted">{{ it.reason }}</span>
            </li>
          </ul>
        </section>

        <ConfirmDialog
          v-if="removeSecretName"
          title="删除这把密钥？"
          :body="`删掉 ${removeSecretName}？保存后它不再可用，模型调用会失败。`"
          :busy="busy"
          @confirm="confirmRemoveSecret"
          @cancel="cancelRemoveSecret"
        />
      </template>
    </template>
  </section>
</template>

<style scoped>
.cfg {
  flex: 1;
  min-height: 0;
  overflow: auto;
  padding: 28px 32px 40px;
  /* 宽屏限宽（doc/48 D1）：输入框拉满 1400px 时，一行字占半米宽。
     **width + max-width 都要**：父级是 column 方向的 flex（.stage），
     margin:auto 会吃掉交叉轴剩余空间、让本项按内容宽度收缩——
     只写 max-width 时，内容少的页面（如成员页）会自动缩成半宽。 */
  width: 100%;
  max-width: 53.75rem;
  margin: 0 auto;
}
.page-head {
  display: flex;
  align-items: flex-end;
  justify-content: space-between;
  gap: 1rem;
  margin-bottom: 1.2rem;
}
.kicker {
  margin: 0;
  color: var(--muted);
  font-size: var(--text-xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}
h2 {
  margin: 0.15rem 0 0;
  font-size: var(--text-xl);
  font-weight: 600;
  letter-spacing: -0.02em;
}
h3, h4 { margin: 0; }
h3 { font-size: var(--text-lg); }
h4 { margin-top: 0.4rem; font-size: var(--text-sm); color: var(--ink-soft); font-weight: 600; }
.card, .pane, .login {
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-card);
  padding: 1.25rem;
}
.login, .card, .editor, .stack, .mcp {
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}
.stack { gap: 0.85rem; }
.split {
  display: grid;
  grid-template-columns: minmax(16rem, 22rem) minmax(0, 1fr);
  gap: 0.85rem;
  align-items: start;
}
.pane { min-width: 0; }
.placeholder {
  min-height: 12rem;
  display: grid;
  place-items: center;
  color: var(--muted);
  text-align: center;
}
.row, .pair, .tabs, .confirm, .item-title, .status li {
  display: flex;
  gap: 0.45rem;
  align-items: center;
  flex-wrap: wrap;
}
.row.spread { justify-content: space-between; }
.fields {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0.7rem;
}
label {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
  font-size: 0.78rem;
  color: var(--ink-soft);
}
.secret { position: relative; display: block; }
/* 「显示」按钮浮在输入框右侧 → 值框要给它留出位置，别把 placeholder 挡住。 */
.secret input { padding-right: 2.9rem; }
/* 被标记删除的密钥行：划掉 + 变淡，别让它看起来还能用。 */
.pair.removed { opacity: 0.55; }
.pair.removed input { text-decoration: line-through; }
/* 规格（子代理系统提示词）：给足高度，别让最后一行被裁成半行（doc/48 D2）。 */
.spec-area { min-height: 18rem; line-height: 1.6; }
input, select, textarea {
  width: 100%;
  height: 36px;
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-control);
  padding: 0 0.7rem;
  background: var(--bg-raised);
  font-size: var(--text-sm);
}
textarea { height: auto; padding: 0.5rem 0.7rem; resize: vertical; line-height: 1.55; }
input:focus, select:focus, textarea:focus {
  outline: none;
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
}
button, .file {
  height: 32px;
  border: 1px solid var(--line-strong);
  background: var(--bg-raised);
  border-radius: var(--radius-control);
  padding: 0 0.8rem;
  font-size: var(--text-sm);
  font-weight: 500;
}
.card > button { align-self: flex-start; }
.file { display: inline-flex; align-items: center; cursor: pointer; }
button:hover:not(:disabled), .file:hover { background: var(--hover); }
.primary {
  border: 0;
  background: var(--accent);
  color: #fff;
}
.primary:hover:not(:disabled) { background: var(--accent-ink); }
.primary:disabled { opacity: 0.55; }
.danger {
  border-color: var(--danger);
  background: var(--bg-raised);
  color: var(--danger);
}
.danger:hover:not(:disabled) { background: var(--danger-soft); }
.text {
  border: 0;
  background: transparent;
  color: var(--muted);
  padding-inline: 0.4rem;
}
.tabs {
  padding: 0.18rem;
  background: var(--bg);
  border-radius: var(--radius-control);
  border: 1px solid var(--line);
}
.subnav { margin: 0 0 1.2rem; align-self: flex-start; }
.tabs button {
  border: 0;
  background: transparent;
  color: var(--ink-soft);
  border-radius: calc(var(--radius-control) - 2px);
}
.tabs button.on {
  background: var(--bg-raised);
  color: var(--accent-ink);
}
.list, .status {
  list-style: none;
  margin: 0.7rem 0 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.4rem;
}
.item {
  width: 100%;
  height: auto;
  text-align: left;
  border-radius: var(--radius-control);
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: 0.2rem;
  padding: 0.7rem 0.75rem;
}
.item.on {
  border-color: var(--accent);
  background: var(--accent-soft);
}
.desc {
  color: var(--ink-soft);
  font-size: var(--text-sm);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}
.badge, .st-ok, .st-warn, .st-bad, .st-muted {
  font-size: 0.72rem;
  border-radius: 999px;
  padding: 0.05rem 0.45rem;
}
.badge { background: var(--accent-soft); color: var(--accent-ink); }
.muted { color: var(--muted); font-size: var(--text-sm); margin: 0; }
.banner, .toast {
  margin: 0 0 0.8rem;
  border-radius: var(--radius-control);
  padding: 0.5rem 0.7rem;
  font-size: var(--text-sm);
}
.banner { color: var(--danger); background: var(--danger-soft); }
.toast { margin: 0; color: var(--accent-ink); background: var(--accent-soft); }
.pair input { width: auto; flex: 1; min-width: 8rem; }
.mcp { border-top: 1px solid var(--line); padding-top: 0.8rem; }
.mcp:first-of-type { border-top: 0; padding-top: 0; }
.check { flex-direction: row; align-items: center; font-size: var(--text-sm); }
.check input { width: auto; height: auto; }
.confirm { color: var(--ink-soft); font-size: var(--text-sm); }
.st-ok { color: var(--accent-ink); background: var(--accent-soft); }
.st-warn { color: var(--warn); background: var(--warn-soft); }
.st-bad { color: var(--danger); background: var(--danger-soft); }
.st-muted { color: var(--muted); background: var(--bg); }
.secret .text {
  position: absolute;
  right: 0.45rem;
  top: 50%;
  height: 24px;
  transform: translateY(-50%);
  background: var(--bg);
  border-radius: var(--radius-control);
  padding: 0 0.45rem;
}
@media (max-width: 980px) {
  .split, .fields { grid-template-columns: 1fr; }
  .pair { flex-direction: column; align-items: stretch; }
  .pair input { width: 100%; }
  .pair button { align-self: flex-start; }
  .cfg { padding: 1rem 0.8rem 2rem; }
}
</style>

<style scoped>
/* 模型供应商页（doc/111 M7） */
.provider-card h3 { display: flex; align-items: center; gap: 0.4rem; flex-wrap: wrap; }
.provider-card .logo { font-size: 1.15rem; }
.provider-card .muted-badge { background: var(--bg); color: var(--muted); }
.provider-card .keylink { font-size: var(--text-sm); color: var(--accent-ink); text-decoration: none; }
.provider-card .keylink:hover { text-decoration: underline; }
.provider-card .small { font-size: 0.75rem; }
.provider-card .spacer { flex: 1; }
.provider-card .fields { display: grid; grid-template-columns: 1fr 1fr; gap: 0.7rem; }
.provider-card label { display: flex; flex-direction: column; gap: 0.3rem; font-size: 0.78rem; color: var(--ink-soft); }
.provider-card .check { flex-direction: row; align-items: center; font-size: var(--text-sm); }
.provider-card .check input { width: auto; height: auto; }
.provider-card input {
  width: 100%; height: 36px; border: 1px solid var(--line-strong);
  border-radius: var(--radius-control); padding: 0 0.7rem;
  background: var(--bg-raised); font-size: var(--text-sm);
}
.provider-card input:focus { outline: none; border-color: var(--accent); box-shadow: 0 0 0 3px var(--accent-soft); }
.provider-card button {
  height: 32px; border: 1px solid var(--line-strong); background: var(--bg-raised);
  border-radius: var(--radius-control); padding: 0 0.8rem; font-size: var(--text-sm); font-weight: 500;
}
.provider-card button:hover:not(:disabled) { background: var(--hover); }
.provider-card .primary { border: 0; background: var(--accent); color: #fff; }
.provider-card .primary:hover:not(:disabled) { background: var(--accent-ink); }
.provider-card .danger { border-color: var(--danger); background: var(--bg-raised); color: var(--danger); }
.provider-card .danger:hover:not(:disabled) { background: var(--danger-soft); }
.provider-card button:disabled { opacity: 0.55; }
@media (max-width: 980px) {
  .provider-card .fields { grid-template-columns: 1fr; }
}
</style>

<style scoped>
/* LLM 网关块（doc/112 M6） */
.gw-sub { margin: 0.75rem 0 0.25rem; font-size: var(--text-sm); font-weight: 600; }
.gw-table { width: 100%; border-collapse: collapse; font-size: var(--text-sm); }
.gw-table th, .gw-table td { text-align: left; padding: 0.3rem 0.45rem; border-bottom: 1px solid var(--line); }
.gw-table th { color: var(--muted); font-weight: 500; }
.gw-table .mono { font-family: ui-monospace, monospace; font-size: 0.78rem; }
.gw-table .st-ok { color: var(--accent-ink); }
.gw-table .st-bad { color: var(--danger); }
.gw-table .st-warn { color: var(--warn, #b45309); }
.budget-edit { display: inline-flex; gap: 0.3rem; align-items: center; }
.budget-input { width: 4.5rem; height: 28px; border: 1px solid var(--line-strong); border-radius: var(--radius-control); padding: 0 0.4rem; background: var(--bg-raised); font-size: var(--text-sm); }
.budget-select { height: 28px; border: 1px solid var(--line-strong); border-radius: var(--radius-control); background: var(--bg-raised); font-size: var(--text-sm); }
.budget-edit button { height: 28px; padding: 0 0.5rem; }
</style>
