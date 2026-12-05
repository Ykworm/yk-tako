import { ref } from 'vue'
import { readTenant } from './auth'
import {
  ApiError,
  CODE_NOT_RESUMABLE,
  CODE_QUESTION_ANSWERED,
  CODE_RESUME_EXHAUSTED,
  CODE_RUN_ALIVE,
  CODE_SESSION_MISSING,
  CODE_SESSION_RUNNING,
  CODE_WORKSPACE_MISSING,
  getLog,
  getQuestions,
  getRun,
  getSession,
  openRunStream,
  parseMedia,
  postAnswer,
  postResume,
  postRuns,
  type Frame,
  type MediaRef,
  type NetworkMode,
  type PostImage,
  type QuestionDecision,
  type QuestionRow,
  type Row,
  type SkillPreviewEntry,
  type SkillPreviewSource,
  type RunID,
  type SessionID,
  type Usage,
} from './api'

export type Bubble = {
  key: string
  runId: RunID | null
  role: 'user' | 'assistant'
  text: string
  // 媒体引用（doc/32 A5）：从行内占位行解析；图片渲染成 <img>（GET /api/media 换字节流），
  // 其他媒体给文件片。text 是剥掉占位行后的正文——占位行是模型/存储的坐标，不上页面。
  media?: MediaRef[]
  // 'interrupted' = 这场 run 崩了，但账本还在、可以被接管（doc/30 §8）。
  // 它不是失败：失败没有可续的东西，中断有。
  state: 'queued' | 'streaming' | 'offline' | 'done' | 'error' | 'stopped' | 'interrupted'
  usage?: Usage
  // 本 tab 亲历收尾却全程无 usage 帧（厂商不报账单）→ 显示「用量 ?」，不静默。
  usageUnknown?: boolean
  // interrupted 态专用：还能不能续（续跑次数没耗尽）。false = 次数用尽，只能重发。
  resumable?: boolean
  // 这一拍开始流式的时刻（epoch ms）：页面上的「正在思考 · Ns」从它起算。
  // 进入 streaming 时打点（排队不算——排队有自己那行注释），续跑/接管的段重新打。
  startedAt?: number
  // board 是任务看板的结构态（doc/41 §5.2 的 kind=task 帧）：紧凑视图文本。
  // 它是**结构**（前端按行解析渲染状态色），不是让前端去猜自然语言回执。
  board?: string
  // reasoning 是本轮的思考文本（19v6-01 §2 的 kind=reasoning 帧，按增量拼接）：
  // **只实时、不落库**——收口由 runlog 重建、刷新/翻页后即消失，是有意的取舍。
  reasoning?: string
  // reasoningOpen 是思考区块的展开态：**默认收起**，流式期间用户点 summary 手动展开/收起
  // （App.vue 的 onReasoningToggle 写回此字段）；段封口（state 转 done）时收回默认收起态。
  reasoningOpen?: boolean
  // questions 是这一轮里的等人记录（doc/47 §5.2 的 kind=question 帧）：问题与方案审批
  // 都落在这里。驳回后模型重交方案会产生新 id，所以是数组而不是单字段。
  // 面板的草稿/选中态是纯视图状态，留在 App.vue，不污染对话数据。
  questions?: AskQuestion[]
  // fileRef 是 Flow 终态交付附带的结果文件引用（doc/89：runlog 的 file_ref 行）：
  // 一个交付 run 至多一个，挂在该 run 的第一条 assistant 气泡上，点开走 openDockFile。
  fileRef?: FileRef
  // tools 是本轮的工具调用（doc/59）：每次调用一张卡，`web_search` / `web_fetch` /
  // `read_file` / `bash` 与技能三件同一份；默认一行摘要，展开看参数与回执原文。
  tools?: ToolCard[]
  // 第一张卡出现在正文之前 → 卡片画在正文上方。历史面恒为真：runlog 的 root 正文行
  // 是整场 Σ 出来的一行、最后才写（store.go writeTurnRows），工具行全在它前面；
  // 实时路径看工具帧是否早于第一个 delta。
  toolsFirst?: boolean
  // 历史气泡的行号（= key 里的 offset）。翻页时用来判定工具行是否早于它所属的气泡。
  logOffset?: number
  // segmentCallId 是这一段的结束时点（doc/47 §5.5）：一条含提问的 assistant 行按 segments 切成
  // 多段，第 i 段的 segmentCallId = segments[i].toolCallId；最后一段没有。问题行按它挂回本段。
  segmentCallId?: string
  // empty = 切出来的空段（提问前一个字都没说 / 结尾空段）：页面上不画空气泡框，
  // 只保留它挂的问题卡或工具卡。
  empty?: boolean
}

// 一张工具卡。callId 是配对键（帧与 runlog 行同一个 toolCallId）；
// output 是工具回执原文——模型看到的就是它（D33 之后技能正文是 marker，不是重新读盘）。
// startedAt 是调用帧到的时刻：回执还没来、卡片显示「执行中 · Ns」时按它计秒。
export type ToolCard = { callId: string; name: string; args: string; output?: string; agent?: string; startedAt?: number }

// FileRef 是一条 file_ref 日志行的渲染形（doc/89 §2.3）：Flow 结果发布后交付 run 的
// runlog 里落一行 {path,title}，path 是相对 content 根的逻辑路径（点开 md 预览用的那一份）。
export type FileRef = { path: string; title: string }

export type AskQuestion = {
  id: string
  // 发起这次等待的工具调用 id（doc/47 §5.5）：历史重建按它把问题卡挂回 runlog 分段的切点。
  toolCallId?: string
  kind: 'question' | 'plan' | 'install'
  text: string
  options: string[]
  status: 'pending' | 'answered' | 'stale'
  // 方案行：approve = 批准（submitted 非空 = 人改写过全文）；revise = 驳回要求修改。
  // 安装行：approve = 装；cancel 的结果（「用户取消了安装。」）由答案端点直接写进 submitted。
  decision?: 'approve' | 'revise' | 'cancel'
  submitted?: string
  // 安装提议（doc/52 C3/D24）：**只从 args 解析**，不从模型正文里找按钮或链接。
  // 来源、候选全表、选中集都是程序解析出来的事实，卡片照它渲染。
  install?: InstallProposal
  error?: string
}

export type InstallProposal = {
  source: SkillPreviewSource
  skills: string[]
  candidates: SkillPreviewEntry[]
  warnings: string[]
}

// installProposal 解 kind=install 行（或帧）的 args。坏 JSON / 少了 source 就当没有提议——
// 卡片退化成「这条安装确认读不出来」，不给按钮（点不到的安装授权总比误装好）。
function installProposal(args?: string): InstallProposal | undefined {
  if (!args) return undefined
  try {
    const parsed = JSON.parse(args) as Partial<InstallProposal>
    if (!parsed || typeof parsed !== 'object' || !parsed.source || !Array.isArray(parsed.candidates)) {
      return undefined
    }
    return {
      source: parsed.source,
      skills: Array.isArray(parsed.skills) ? parsed.skills.filter((x): x is string => typeof x === 'string') : [],
      candidates: parsed.candidates,
      warnings: Array.isArray(parsed.warnings) ? parsed.warnings.filter((x): x is string => typeof x === 'string') : [],
    }
  } catch {
    return undefined
  }
}

// 附件（composer 选用）：name 供 chip 显示，img 随 postRuns 上行。
export type Attachment = { name: string; img: PostImage }

// 一条待投投递 = 已渲染的 user 气泡 + 它那条 assistant 气泡 + 请求前就定下的 messageId
// （19v6-01 §1 情形 3：重发不换 id）。
// workspaceId 只在懒建会话时用：发送那一刻决定这条消息落哪个项目（doc/35）。
type Pending = {
  messageId: string
  text: string
  assistant: Bubble
  images?: PostImage[]
  workspaceId?: string | null
  // executionMode 是用户显式选择的执行方式（doc/85 §4；施工包 §5.1）：
  // 缺省 agent；/flow 只取输入最前面的一个指令，普通文本里的 /flow 不切模式。
  executionMode?: 'agent' | 'flow'
  // networkMode 是联网策略（95-flow-net-hitl §4.1）：缺省 autonomous；随 POST /api/runs 上行。
  networkMode?: NetworkMode
}

const LS_SESSION = 'tako.sessionId'
const LS_WORKSPACE = 'tako.workspaceId'

// 每个工作区各记自己的会话。切走再切回来要能把原来的对话拉出来，不能共用一个键。
function tenantSessionKey(tenantId: string): string {
  return tenantId ? `${LS_SESSION}.${tenantId}` : LS_SESSION
}

function readStoredSession(): SessionID | null {
  const tenantId = readTenant().id
  const key = tenantSessionKey(tenantId)
  const scoped = localStorage.getItem(key)
  if (scoped) return scoped as SessionID
  if (!tenantId) return null
  const legacy = localStorage.getItem(LS_SESSION)
  if (!legacy) return null
  localStorage.setItem(key, legacy)
  localStorage.removeItem(LS_SESSION)
  return legacy as SessionID
}

function writeStoredSession(id: SessionID, tenantId: string) {
  localStorage.setItem(tenantSessionKey(tenantId), id)
  if (localStorage.getItem(LS_SESSION) === id) localStorage.removeItem(LS_SESSION)
}

// 当前项目也只属当前租户：切走再切回来，各看各的落点（doc/35：服务端不保存「我正在看哪个项目」）。
function tenantWorkspaceKey(tenantId: string): string {
  return tenantId ? `${LS_WORKSPACE}.${tenantId}` : LS_WORKSPACE
}

function readStoredWorkspace(): string | null {
  return localStorage.getItem(tenantWorkspaceKey(readTenant().id))
}

function writeStoredWorkspace(id: string | null, tenantId: string) {
  const key = tenantWorkspaceKey(tenantId)
  if (id) localStorage.setItem(key, id)
  else localStorage.removeItem(key)
}
const POLL_MS = 400
// 断流后的重新接管退避：与 mutation.ts:144 的事件流重建同值（3s，网络抖动不至于狂刷）。
const STREAM_RETRY_MS = 3000
// 冗余信号核对节奏：每 STATUS_EVERY_MS 查一次 session（≈2s 一次 GET），与帧面无关——
// 帧面走流（doc/31 §11），状态核对自己走表；后台实例不挂流，只靠这一拍发现 run 结束。
// 「会话没有活 run」与「runlog 已定稿」是同一笔 PG 事务写入（19v6-03 D1：UPDATE runs 落终态 +
// assistant 行入 runlog），所以状态落定必然意味着 runlog 已定稿；terminal 帧是提交后的 Redis 半、
// 可能比状态晚到，收口本就以 log 为准，这一拍只会让收口提前，不会误收。
const STATUS_EVERY_MS = 2000
// 看门狗（半开流，doc/31 §11）：流可以「连着、但不推帧、也不报错」——服务端那半边已经死了，
// 中间那层代理却把连接留着（上游一死浏览器收不到 FIN/error，于是一条流静默地挂着）。
// 这时状态查询照常说 run 在跑，页内就永远等不到帧，页面上只剩一个转圈。
// 判据：连着几拍没有新帧到过（一拍 = STATUS_EVERY_MS）。动作：重放重接管。
// 8 拍 ≈ 16s；连着几次都没救回来就翻倍退避（最长 64 拍 ≈ 128s），一收到帧就清零。
const WATCHDOG_QUIET_TICKS = 8
const WATCHDOG_MAX_TICKS = 64
// 窗口化初始游标 = max(0, 高水位 - HISTORY_WINDOW)（19v6-01 §3：初始值不是 0；窗口大小客户端定）。
// 10 = 刷新后先见最近五轮，更早的上滚翻页拿（U5）。
const HISTORY_WINDOW = 10
const PAGE = 10

// 等帧的 options 藏在 args 的原始参数 JSON 里（doc/47 §5.2）；坏 JSON 只是没有快捷按钮。
function frameOptions(args?: string): string[] {
  if (!args) return []
  try {
    const parsed = JSON.parse(args) as { options?: unknown }
    return Array.isArray(parsed.options)
      ? parsed.options.filter((x): x is string => typeof x === 'string')
      : []
  } catch {
    return []
  }
}

function questionFromFrame(f: Frame): AskQuestion {
  const install = f.name === 'skill_install' ? installProposal(f.args) : undefined
  return {
    id: f.messageId ?? '',
    toolCallId: f.toolCallId,
    kind: f.name === 'submit_plan' ? 'plan' : f.name === 'skill_install' ? 'install' : 'question',
    text: f.text ?? '',
    options: frameOptions(f.args),
    status: 'pending',
    ...(install ? { install } : {}),
  }
}

function questionFromRow(row: QuestionRow): AskQuestion {
  const install = row.kind === 'install' ? installProposal(row.args) : undefined
  return {
    id: row.questionId,
    toolCallId: row.toolCallId,
    kind: row.kind,
    text: row.question,
    options: frameOptions(row.args),
    status: row.status,
    decision: row.decision,
    ...(row.answer ? { submitted: row.answer } : {}),
    ...(install ? { install } : {}),
  }
}

// upsertQuestion 按行 id 合并：帧会重发（resume/Runlive 重建），同一行不能画两遍；
// 已在本地答过的记录不被旧帧打回 pending。
function upsertQuestion(b: Bubble, q: AskQuestion) {
  // **别写成 `b.questions ?? (b.questions = [])`**：赋值表达式的值是**原始数组**（raw），
  // 不是 reactive proxy——后面的 `list.push()` / `list[i] = …` 就绕过了响应式 set 拦截器。
  //
  // 精确的触发条件是「赋值与改值之间**隔着 await**」：赋值标脏 → await 期间 Vue 渲染一次
  // （读到当时的值）→ 之后的 raw 赋值不再标脏 → 界面停在 await 那会儿的样子
  // （`ProjectsView.vue` 的 `loadFiles` 就栽在这：文件列表永远空白）。
  //
  // **这里赋值后紧接着 push、中间没有 await，所以它今天并没有真的坏**
  // （`web/test/reactive-trap.test.ts` 的第三条断言把这点钉住了）。
  // 仍然改成「先判空、再从对象里读出来用」，是防将来有人在这里插一个 await 时静默坏掉。
  if (!b.questions) {
    b.questions = []
  }
  const list = b.questions
  const i = list.findIndex((x) => x.id === q.id)
  if (i < 0) {
    list.push(q)
    return
  }
  if (list[i].status === 'answered' || list[i].status === 'stale') return
  list[i] = { ...list[i], ...q }
}

// 工具事件 → 工具卡的增量（doc/59）：帧与 runlog 两条路径共用这一个形状。
// 不按工具名丢帧——`web_search` / `web_fetch` / `bash` 与技能三件一样进气泡；
// 名字只影响标签措辞（App.vue 的 toolCardLabel）。
type ToolEvent = { callId: string; name: string; args?: string; output?: string; agent?: string }

function toolFrameEvent(f: Frame): ToolEvent | null {
  if (f.kind !== 'tool_call' && f.kind !== 'tool_result') return null
  if (!f.toolCallId || !f.name) return null
  return {
    callId: f.toolCallId,
    name: f.name,
    args: f.kind === 'tool_call' ? (f.args ?? '') : undefined,
    output: f.kind === 'tool_result' ? (f.output ?? '') : undefined,
    agent: f.agent || undefined,
  }
}

// toolRowEvent 是同一条事件的 runlog 形态（刷新/翻页时用）：payload 是结构化 JSON，
// text 是给人看的 `name(args)` 或结果原文——payload 缺了就退回 text。
function toolRowEvent(r: Row): ToolEvent | null {
  if (r.role !== 'tool_call' && r.role !== 'tool_result') return null
  let p: { name?: string; args?: string; output?: string; toolCallId?: string } = {}
  try {
    p = r.payload ? (JSON.parse(r.payload) as typeof p) : {}
  } catch {
    return null
  }
  if (!p.name || !p.toolCallId) return null
  return {
    callId: p.toolCallId,
    name: p.name,
    args: r.role === 'tool_call' ? (p.args ?? r.text) : undefined,
    output: r.role === 'tool_result' ? (p.output ?? r.text) : undefined,
    agent: r.agent || undefined,
  }
}

// WAIT_TOOL_NAMES 与后端 waitToolNames 同词表（doc/47 §5.5）：这些调用会在正文里留下切点。
const WAIT_TOOL_NAMES = new Set(['ask_user', 'submit_plan', 'skill_install'])

// fileRefRowEvent 解 file_ref 日志行（doc/89 §2.3）：text 是 {"path":…,"title":…}
// （已发布）或 {"status":"pending"}（发布未就位的罕见竞态）。只有带 path 的行才渲染成
// 文件引用；status 行本期留白——入口由详情页/Flow 卡随 flows_changed 补上。
function fileRefRowEvent(r: Row): FileRef | null {
  if (r.role !== 'file_ref') return null
  try {
    const p = JSON.parse(r.text) as { path?: unknown; title?: unknown }
    if (!p || typeof p.path !== 'string' || !p.path) return null
    return { path: p.path, title: typeof p.title === 'string' && p.title ? p.title : p.path }
  } catch {
    return null
  }
}

function isWaitToolRow(r: Row): boolean {
  const ev = toolRowEvent(r)
  return !!ev && WAIT_TOOL_NAMES.has(ev.name)
}

// 一批行里只要有回执找不到同批的调用行，那张工具卡就只有输出、拿不到参数
// （调用先于回执落账，它一定在更早一页）：调用方据此把窗口再往更早扩一页。
function hasUnpairedToolResult(rows: Row[]): boolean {
  const calls = new Set<string>()
  for (const r of rows) {
    const ev = toolRowEvent(r)
    if (ev && r.role === 'tool_call') calls.add(ev.callId)
  }
  for (const r of rows) {
    const ev = toolRowEvent(r)
    if (ev && r.role === 'tool_result' && !calls.has(ev.callId)) return true
  }
  return false
}

// mergeTool 把一次 call/result 叠到气泡的工具列表上（按 callId 配对；顺序按首次出现）。
function mergeTool(b: Bubble, ev: ToolEvent) {
  if (!b.tools) {
    b.tools = []
  }
  const list = b.tools
  const hit = list.find((x) => x.callId === ev.callId)
  if (!hit) {
    // 第一张卡到达时正文还一个字都没有 → 这次调用发生在任何文本之前，卡片排到正文上方。
    if (!b.text) b.toolsFirst = true
    list.push({
      callId: ev.callId,
      name: ev.name,
      args: ev.args ?? '',
      startedAt: Date.now(),
      ...(ev.output !== undefined ? { output: ev.output } : {}),
      ...(ev.agent ? { agent: ev.agent } : {}),
    })
    return
  }
  if (ev.args && !hit.args) hit.args = ev.args
  if (ev.output !== undefined) hit.output = ev.output
  if (ev.agent && !hit.agent) hit.agent = ev.agent
}

// 观察者（watcher）：跟着一场 run 的那个对象——收帧、画气泡、定时查会话状态、到点收口。
// 一场 run 在一个会话实例里至多一个。三个动作显式分开：
//   detach   转后台：关流、不再跟帧，状态定时器留着（run 结束照样收口）；
//   reattach 回前台：从第 1 帧重放重建实时段；
//   stop     永久废弃这个实例/会话：关流、清定时器、结束等待（不收口）。
export type Watcher = { detach(): void; reattach(): void; stop(): void }

export function useChat() {
  const sessionId = ref<SessionID | null>(null)
  const bubbles = ref<Bubble[]>([])
  const draft = ref('')
  const attachments = ref<Attachment[]>([])
  const busy = ref(false)
  // 这场会话当前有活 run（以服务端状态为准）。它跟 busy 分开：run 可能是别的 tab / 别的端
  // 发起的，本实例没有观察者，但页面上照样得给出停止入口。
  const liveRunId = ref<RunID | null>(null)
  const pending = ref<Pending[]>([])
  // 工具行可能先于气泡到达（翻页时 tool_call 行排在它那场的 assistant 行之前）：
  // 按 runId 排队的卡片事件，等那场的气泡出现再合并。
  const pendingTools = new Map<RunID, ToolEvent[]>()
  // 历史窗口里已经拉过问答档案的 run：一个窗口最多 PAGE 个 run，按 run 拉一次即可（doc/47 §5.5）。
  const questionsLoaded = new Set<RunID>()
  const loadingOlder = ref(false)
  const atStart = ref(true)
  // 新对话落点（doc/44 §2.2）：null = 让服务端挂默认项目。
  const activeWorkspaceId = ref<string | null>(readStoredWorkspace())
  // 联网策略（95-flow-net-hitl）：本机偏好，默认 autonomous；随每场 run 上行写进 flow_runs.net_policy。
  const NETWORK_MODE_KEY = 'tako.networkMode'
  const networkMode = ref<NetworkMode>((() => {
    const raw = localStorage.getItem(NETWORK_MODE_KEY)
    return raw === 'full' || raw === 'ask_each' || raw === 'autonomous' ? raw : 'autonomous'
  })())
  function setNetworkMode(mode: NetworkMode) {
    networkMode.value = mode
    localStorage.setItem(NETWORK_MODE_KEY, mode)
  }

  // 多会话并发（台账 60）：每个实例一份状态。active = 当前屏幕上显示的那个。
  // 只有 active 实例能写「最后打开的会话/项目」两个存储键——后台实例收口时不许
  // 把用户正在看的会话改回去。单实例阶段默认 true；管理器接入后用 setActive 切换。
  const active = ref(true)
  function setActive(v: boolean) {
    active.value = v
    // 只有激活实例挂流（doc/31 §11 D2）：切走同步关流（后台不跟帧），切回让观察者从第 1 帧重建。
    for (const w of [...watchers.values()]) {
      if (v) w.reattach()
      else w.detach()
    }
  }

  // 对齐游标：只在拉 log 时前进（19v6-02 不变量）。翻页游标是 loadOlder 里的临时值，不碰它。
  let runlogOffset = 0
  // 已渲染最老一行的 offset（含本 tab 乐观渲染的气泡所对应的行）；0 = 还没渲染任何历史。
  let oldestOffset = 0
  let pollToken = 0
  let pumping = false
  // 本实例正在跟的 run：同一场 run 只许一个观察者，接管（reconcile / 空转探测）时靠它去重。
  const watchers = new Map<RunID, Watcher>()
  // 令牌换代的统一收尾：观察者永久废弃（stop 只 resolve、不收口），再同步清空表。
  // 忙态计数不动——那由各函数自己的 resetBusy 与 watchRun 的 finally 负责。
  function stopWatchers() {
    for (const w of [...watchers.values()]) w.stop()
    watchers.clear()
  }
  // 正在投递（POST 在飞、runId 还没回来）的条数。会话状态核对时要认出「这一轮是我自己的」，
  // 否则会把同一轮按历史再重放一遍（登录观察者与首条消息赛跑时真实发生过）。
  let delivering = 0
  // busy 是「本实例正拿着这一轮」的计数，不是布尔开关：投递与多个观察者并存时，
  // 先结束的那个不能把页面上的停止入口一起关掉。
  let busyHolds = 0
  function holdBusy() {
    busyHolds++
    busy.value = true
  }
  function releaseBusy() {
    if (busyHolds > 0) busyHolds--
    if (busyHolds === 0) busy.value = false
  }
  // 换会话/换租户时，旧投递与旧观察者都已作废（token 变了）：计数从零重来。
  function resetBusy() {
    busyHolds = 0
    busy.value = false
  }
  // 本 tab 投递时乐观渲染过的 user 行（气泡当场就有）的 messageId 集合。收口补渲染（drainLog）
  // 拉到的 log 行里，靠它认出自己的 user 行跳过，免得画两遍；messageId 是投递前就定好、
  // 服务端原样回写的那个（19v6-01 §1）。
  const renderedMessageIds = new Set<string>()

  // 返回值必须是数组里的**响应式**元素：观察者的事件回调直接改这个对象的字段（text/questions/state），
  // 拿原始对象改不会触发重渲染（send 经 pending 拿到的正好是代理，reconcile 重建的不会）。
  function push(b: Bubble): Bubble {
    bubbles.value.push(b)
    return bubbles.value[bubbles.value.length - 1]
  }

  function newMessageId(): string {
    return `m_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`
  }

  // 投递 = 乐观渲染两条气泡，真正发不发交给 pump（忙时留在队里，不变成错误）。
  // 带图投递：乐观 user 气泡先只出文字，图在收口 drainLog 认出自己的 user 行时按服务端
  // 真源回填（path/sha 由服务端内容寻址铸出，本地不预演第二套）。
  function send() {
    let text = draft.value.trim()
    const imgs = attachments.value.map((a) => a.img)
    if (!text && !imgs.length) return
    // 斜杠选择（doc/85 §4；施工包 §12.2）：只识别输入最前面的一个指令——/flow。
    // agent 是默认方式，不提供 /agent 指令（不打斜杠就是它）。
    // 指令只负责选执行方式，正文剥掉指令本体；普通文本中间出现的 /flow 不切模式。
    let mode: 'flow' | undefined
    if (text === '/flow' || text.startsWith('/flow ') || text.startsWith('/flow\n')) {
      mode = 'flow'
      text = text.slice('/flow'.length).trim()
    }
    if (!text && !imgs.length) return
    draft.value = ''
    attachments.value = []
    const messageId = newMessageId()
    renderedMessageIds.add(messageId)
    push({ key: `${messageId}:user`, runId: null, role: 'user', text, state: 'done' })
    const assistant = push({ key: `${messageId}:assistant`, runId: null, role: 'assistant', text: '', state: 'queued' })
    pending.value.push({
      messageId,
      text,
      assistant,
      images: imgs.length ? imgs : undefined,
      workspaceId: sessionId.value ? undefined : activeWorkspaceId.value,
      executionMode: mode,
      networkMode: networkMode.value,
    })
    void pump()
  }

  // 切当前项目只改「下一场新对话落哪」；已经打开的会话不跟着换项目。
  function setActiveWorkspace(id: string | null) {
    activeWorkspaceId.value = id
    if (active.value) writeStoredWorkspace(id, readTenant().id)
  }

  // 打开项目页里的一场会话：丢掉屏幕上的旧对话，按同一个 reconcile 四步重建。
  async function openSession(id: SessionID) {
    pollToken++
    stopWatchers()
    sessionId.value = null
    pending.value = []
    bubbles.value = []
    draft.value = ''
    attachments.value = []
    resetBusy()
    liveRunId.value = null
    loadingOlder.value = false
    renderedMessageIds.clear()
    pendingTools.clear()
    questionsLoaded.clear()
    runlogOffset = 0
    oldestOffset = 0
    atStart.value = true
    if (active.value) writeStoredSession(id, readTenant().id)
    return reconcile(id)
  }

  // 队列泵（19v6-01 §1「409 = 客户端本地排队、本轮收口后补投」）：本 tab 有 run 在跑、
  // 或闸被别的 tab 占着，都退避重查而不是把消息判死。
  async function pump() {
    if (pumping) return
    pumping = true
    const token = pollToken
    try {
      while (token === pollToken && pending.value.length) {
        if (busy.value || !(await gateIdle())) {
          await sleep(POLL_MS)
          continue
        }
        await deliver(pending.value.shift() as Pending)
      }
    } finally {
      pumping = false
    }
  }

  // 对齐游标是 **session 作用域**的：本地会话一被丢弃（404 自愈 / 新对话），旧 session 的高水位
  // 对新会话毫无意义——留着它，收口就会从「新会话里根本不存在的偏移」往下拉，永远拉不到定稿行。
  function dropSession() {
    const id = sessionId.value
    sessionId.value = null
    // 后台实例不许动存储键：那个键属于用户正在看的会话。
    if (active.value) {
      const key = tenantSessionKey(readTenant().id)
      if (localStorage.getItem(key) === id) localStorage.removeItem(key)
      if (id && localStorage.getItem(LS_SESSION) === id) localStorage.removeItem(LS_SESSION)
    }
    runlogOffset = 0
    oldestOffset = 0
    atStart.value = true
  }

  // 变更同步（doc/46 Loop A）：这场会话在别的窗口被删了。整页气泡作废、清存储键，
  // 给页面一条可展示的死因；用户再发言会懒建新会话，不拦。
  const sessionGone = ref('')
  function closeOnDeleted(id: string) {
    if (!sessionId.value || sessionId.value !== id) return
    pollToken++
    stopWatchers()
    dropSession()
    pending.value = []
    bubbles.value = []
    draft.value = ''
    attachments.value = []
    resetBusy()
    liveRunId.value = null
    renderedMessageIds.clear()
    sessionGone.value = '这场会话已在其它窗口删除。'
  }

  // gateIdle：闸空 = 会话没有活 run（19v6-01 §4）。404 = 本地 sid 已被 reset 清成僵尸，
  // 它必然不占闸——丢掉本地值连同游标，这一条改走懒建；其余查不到一律算「不空」，宁可下一拍再试。
  // 顺带把「这场会话有活 run」记到 liveRunId：闸是别的 tab/端占着时，当前页面也得能叫停。
  async function gateIdle(): Promise<boolean> {
    const sid = sessionId.value
    if (!sid) return true
    try {
      const status = await getSession(sid)
      liveRunId.value = status.liveRunId ?? null
      return !status.liveRunId
    } catch (e) {
      if (isNotFound(e)) {
        dropSession()
        liveRunId.value = null
        return true
      }
      return false
    }
  }

  // probeLive：空转时低频率核对这场会话有没有活 run。
  // 为什么要主动问：run 可能是另一个 tab / 另一台设备发起的，本实例没有任何本地信号；
  // 不查的话「当前会话正在跑」这件事在这一页上根本不存在——没有停止入口，也看不到输出。
  // 发现了就接管帧面（从第 1 帧重放，与 reconcile 同一套），收口仍以 runlog 为准。
  async function probeLive() {
    const sid = sessionId.value
    if (!sid || busy.value || pending.value.length) return
    const token = pollToken
    let status
    try {
      status = await getSession(sid)
    } catch {
      return // 这一拍没结论，下一拍再来
    }
    if (token !== pollToken) return
    liveRunId.value = status.liveRunId ?? null
    if (!status.liveRunId || watchers.has(status.liveRunId)) return
    const assistant = push({
      key: `${status.liveRunId}:live`,
      runId: status.liveRunId,
      role: 'assistant',
      text: '',
      state: 'streaming',
      startedAt: Date.now(),
    })
    void watchRun(status.liveRunId, assistant, token)
  }

  async function deliver(p: Pending) {
    const assistant = p.assistant
    const token = pollToken
    const tenantAtSend = readTenant().id
    assistant.state = 'streaming'
    assistant.startedAt = Date.now()
    assistant.text = ''
    assistant.reasoning = ''
    delivering++
    holdBusy()
    try {
      const resp = await postWithFreshSession(p)
      if (active.value) writeStoredSession(resp.sessionId, tenantAtSend)
      if (token !== pollToken) return
      sessionId.value = resp.sessionId
      assistant.runId = resp.runId
      liveRunId.value = resp.runId
      flushPendingTools(assistant)
      await watchRun(resp.runId, assistant, token)
    } catch (e) {
      if (token !== pollToken) return
      if (isBusy(e)) {
        // 别的客户端抢到了闸：什么都不写（19v6-01 §1），所以原样回队首等补投，不是投递失败。
        // 但「新对话」之后的补投属于另一个会话，不能把它塞回队列（幽灵消息）。
        assistant.state = 'queued'
        if (token === pollToken) pending.value.unshift(p)
      } else {
        assistant.state = 'error'
        // message 就是信封里的弹窗文案（doc/40），不用再拼错误串。
        assistant.text = e instanceof ApiError ? `投递失败：${e.message}` : '投递失败'
      }
    } finally {
      delivering--
      if (token === pollToken) releaseBusy()
    }
  }

  // 僵尸 sessionId 自愈：本地存的 sid 被 dev reset / 空重启清走之后，带它投递只会在 19v6-01 §1 的准入
  // 检查上稳定 404（「带 = 只认登记过的，不隐式创建」）。客户端的补救是认它不存在——
  // 丢掉本地值、不带 sid 重投一次走懒建。只重投这一次，不把 500 之类拖进循环。
  async function postWithFreshSession(p: Pending) {
    const sid = sessionId.value
    // p.workspaceId 是发送那一刻定下的落点；null 表示「明确用默认项目」，不能被事后切换的项目覆盖。
    const targetWorkspace = p.workspaceId !== undefined ? p.workspaceId : activeWorkspaceId.value
    // 已有会话永远不带 workspaceId（带也不会改绑定，反而会被一个已删项目在预检上挡掉）。
    const workspaceId = sid ? undefined : targetWorkspace ?? undefined
    try {
      return await postRuns(p.messageId, p.text, sid ?? undefined, p.images, workspaceId, p.executionMode, p.networkMode)
    } catch (e) {
      if (sid && isNotFound(e)) {
        dropSession()
        return await postRuns(p.messageId, p.text, undefined, p.images, targetWorkspace ?? undefined, p.executionMode, p.networkMode)
      }
      // 落点项目已被删（114001）：清落点、回落默认项目重试一次（doc/46 A2 自愈）。
      // 只对「发送时定下的落点仍等于当前落点」下手——排队期间被人切过落点就不乱清；只重投这一次。
      if (!sid && isWorkspaceMissing(e) && targetWorkspace && activeWorkspaceId.value === targetWorkspace) {
        setActiveWorkspace(null)
        return await postRuns(p.messageId, p.text, undefined, p.images, undefined, p.executionMode, p.networkMode)
      }
      throw e
    }
  }

  // run 的观察入口：同一场 run 只许一个观察者（收口/接管/空转探测都可能碰到同一场），
  // 忙态按持有者计数——先退出的一方不能把别人的停止入口一起关掉。
  async function watchRun(runId: RunID, assistant: Bubble, token: number) {
    if (watchers.has(runId) || token !== pollToken) return
    holdBusy()
    let mine: Watcher | undefined
    try {
      const p = watchRunOnce(runId, assistant, token)
      mine = watchers.get(runId) // 登记发生在 watchRunOnce 的同步前缀里
      await p
    } finally {
      // 只删自己那个：stopWatchers 清表后可能已经有新的观察者登记了同一场 run。
      if (mine && watchers.get(runId) === mine) watchers.delete(runId)
      if (liveRunId.value === runId) liveRunId.value = null
      if (token === pollToken) releaseBusy()
    }
  }

  // 状态探测的三态：settled = 这场 run 已结束（liveRunId 变空或易主）；live = 还在跑；
  // unknown = 连不上引擎（引擎挂了 / 断网 / 代理断了）。unknown 以前被当成「未结束」，
  // 于是 SSE 连接半开着、一个 error 都不来时页面永远转圈——现在它要能标 offline。
  type RunProbe = 'settled' | 'live' | 'unknown'

  // 19v6-01 §2 的帧处理规则原样搬进 applyFrame（一个字不改）；这里只管「怎么把帧喂进来、
  // 什么时候收口」。帧面走 SSE 流（doc/31 §11）：terminal 帧 / gone 事件 / 会话状态落定，
  // 三者任一即收口（19v6-02 第 4 步），不押注单一信号。
  //
  // 连接序号（attachment）：每次新建、关闭或废弃一条流都递增。事件回调与重连定时器记下
  // 创建时的序号；触发时序号不一致 = 自己属于旧连接，不能改气泡、收口或再建流。
  async function watchRunOnce(runId: RunID, assistant: Bubble, token: number): Promise<void> {
    let stopped = false
    let settling: Promise<void> | null = null
    let es: EventSource | null = null
    let attachment = 0
    let retryTimer: ReturnType<typeof setTimeout> | null = null
    let statusTimer: ReturnType<typeof setTimeout> | null = null
    let statusInFlight: Promise<RunProbe> | null = null
    // 上一拍状态查询之后有没有新帧到过：区分「引擎连不上」与「只是这一拍没帧」。
    let framesSinceTick = 0
    // 连续几拍状态查询连不上：连着两拍才标 offline，一拍抖动不至于让提示闪一下。
    let unknownStreak = 0
    // 当前这条流开了之后还没等到第一帧（重放没开始）：这时不重复开新流。
    let awaitingReplay = false
    // 已应用过的最大 eventOffset：帧契约自带的去重规则（19v6-01 §2「见过的 eventOffset 跳过」）。
    // 看门狗重放时靠它跳过旧帧——不跳过，同一段正文就会被拼两遍。
    let lastAppliedOffset = 0
    // 看门狗计数：连续几拍没有新帧到过（收到帧即清零）。
    let quietTicks = 0
    // 看门狗连着几次都没把流救回来（用来退避，别在安静期反复重放）。
    let watchdogFires = 0
    // 实时分段（doc/47 §5.5）：question 帧到达即封口当前段；封口后第一条正文/工具帧先
    // 新起一段再落内容。答案气泡由 qa 块按 answered 自动渲染，不用额外 push。
    let current = assistant
    let sealed = false
    let segIndex = 0
    const questionRows = new Map<string, QuestionRow>()
    let resolveOnce!: () => void
    let rejectOnce!: (e?: unknown) => void
    const done = new Promise<void>((res, rej) => {
      resolveOnce = () => res()
      rejectOnce = (e) => rej(e)
    })

    const closeStream = () => {
      if (es) {
        es.close()
        es = null
      }
      awaitingReplay = false
    }
    const clearRetry = () => {
      if (retryTimer !== null) {
        clearTimeout(retryTimer)
        retryTimer = null
      }
    }
    const clearStatus = () => {
      if (statusTimer !== null) {
        clearTimeout(statusTimer)
        statusTimer = null
      }
    }
    // 事件入口的统一身份检查：令牌没变、观察者没结束、回调捕获的连接仍是当前连接。
    const isCurrent = (seq: number, src: EventSource) =>
      token === pollToken && !stopped && !settling && seq === attachment && src === es

    const nextSegment = () => {
      if (!sealed) return
      current.state = 'done'
      // 段封口（state 转 done）= 收尾：思考区块收起（用户仍可手动展开回看）。
      current.reasoningOpen = false
      current = push({
        key: `${runId}:live:${++segIndex}`,
        runId,
        role: 'assistant',
        text: '',
        state: 'streaming',
        startedAt: Date.now(),
      })
      sealed = false
    }

    // loadQuestions：等人行的 PG 真源拉一次——刷新后帧面里可能带着已答过的旧 question 帧，
    // 行状态才说明它是不是还在等；帧丢了（runlive 重建）也能把 pending 行补成卡。
    const loadQuestions = async () => {
      try {
        const rows = await getQuestions(runId)
        if (token !== pollToken) return
        for (const row of rows) questionRows.set(row.questionId, row)
        for (const row of rows) {
          // answered 的问题/方案行不补建记录：list 不带答案，画出来只有半截；本 tab 亲历
          // 的记录已在 upsertQuestion 里留住。
          // 安装行例外（doc/52 C5）：它的结论就是程序写回的 answer 文本，list 会带，
          // 刷新后卡片能完整复述「已安装/失败原因」，不留一个空壳。
          if (row.status === 'pending' || (row.kind === 'install' && row.answer)) {
            upsertQuestion(assistant, questionFromRow(row))
          }
        }
      } catch {
        // 列表拉不到不挡帧面：question 帧自己带全文与 args。
      }
    }

    // applyFrame = 今天轮询循环体（chat.ts 原 :758–805）原样搬家。
    const applyFrame = (f: Frame) => {
      if (f.kind === 'resume') {
        // resume 帧（doc/30 §8.3）的 text 是**账本里已产出的整段正文**，不是增量片段——
        // 语义跟 delta 正好相反：这里是**替换**，用 += 会把崩溃前的正文重复拼一遍。
        // 续跑先收敛成单段（doc/47 §5.5），收口再由 runlog 重建。
        current = assistant
        sealed = false
        assistant.text = f.text ?? ''
      } else if (f.kind === 'delta' && f.text) {
        nextSegment()
        current.text += f.text
      }
      // usage 帧（doc/27 §4a）：每枪一帧，多枪取最后一帧（= 下一枪的基线）；
      // 子代理帧（agent 非空）第一版不渲染，跳过。
      if (f.kind === 'usage' && !f.agent) {
        current.usage = {
          promptTokens: f.promptTokens ?? 0,
          completionTokens: f.completionTokens ?? 0,
          window: f.window ?? 0,
        }
      }
      if (f.kind === 'task' && !f.agent) {
        // 看板帧：text = 当前全量看板的紧凑视图（模型的眼睛同一份文本，前端按行渲染）。
        current.board = f.text ?? ''
      }
      if (f.kind === 'question' && !f.agent) {
        // 行已 answered 的旧帧不再立卡（刷新场景）；pending / 无行（列表没拉到）才立。
        const row = f.messageId ? questionRows.get(f.messageId) : undefined
        if (!row || row.status === 'pending') {
          upsertQuestion(current, questionFromFrame(f))
          sealed = true
        }
      }
      if (f.kind === 'reasoning' && !f.agent && f.text) {
        // 思考帧（增量片段）：只画 root（agent 非空 = 子代理，本版不渲染，与 usage/task 同规则）。
        // 只累加文本，**不碰展开态**——思考区块默认收起，流式期间由用户点 summary 手动展开/收起
        // （App.vue 的 onReasoningToggle 写回）。每来一帧就置 true 会把用户刚收起的又顶开。
        current.reasoning = (current.reasoning ?? '') + f.text
      }
      // 工具帧（doc/59）：call 与 result 按 toolCallId 配成一张卡；子代理的也收，
      // 卡片上用 agent 字段标出是谁调的。封口后的工具帧属于下一段。
      const tev = toolFrameEvent(f)
      if (tev) {
        nextSegment()
        mergeTool(current, tev)
      }
    }

    // 状态查询单Flight：状态定时器与断流后的立即查询共用同一份在飞 Promise，不发第二个请求。
    const queryStatus = (): Promise<RunProbe> => {
      if (!statusInFlight) {
        statusInFlight = probeRun(runId, token).finally(() => {
          statusInFlight = null
        })
      }
      return statusInFlight
    }

    // settle：唯一一次收口。先同步关流、让连接序号失效、停掉状态与重连定时器，再 await；
    // 此后到来的 terminal / gone / 状态结果只会见到已有 settling，不会二次收口。
    const settle = (terminalStatus: string | null): Promise<void> => {
      if (stopped) return Promise.resolve()
      if (settling) return settling
      attachment++
      closeStream()
      clearRetry()
      clearStatus()
      settling = (async () => {
        try {
          if (token === pollToken) await closeOut(runId, assistant, terminalStatus)
          resolveOnce()
        } catch (e) {
          rejectOnce(e)
        } finally {
          stopped = true
          attachment++
          closeStream()
          clearRetry()
          clearStatus()
        }
      })()
      return settling
    }

    // detach：切到后台。同步关流、序号失效、清重连定时器；状态定时器留着（run 结束照样收口）；
    // 气泡 state 不动（被切回后 reattach 重放的第一帧到达时才置回 streaming）。
    const detach = () => {
      if (stopped) return
      attachment++
      closeStream()
      clearRetry()
    }

    // stop（D8）：永久废弃这个观察者——同步标 stopped、序号失效、关流、清两个定时器，
    // 最后 resolveOnce 让 watchRun 的 finally 一定跑起来。**不收口**（不拉 log）。
    const stop = () => {
      if (stopped) return
      stopped = true
      attachment++
      closeStream()
      clearRetry()
      clearStatus()
      resolveOnce()
    }

    // reattach（D3）：重新接管 = 关旧流 → 从第 1 帧重放。触发点：后台实例被切回（setActive(true)）、
    // 断流后的重连定时器、状态查询恢复（引擎刚才连不上、现在通了）、看门狗（流半开）。
    //
    // **清场推迟到重放的第一帧到达**：服务端连不上时新流一个帧都拿不到，先清空再开流会把
    // 用户已经看到的正文抹掉、还把状态改回 streaming（离线提示消失）。所以这里只关旧流、换序号，
    // 等第一条重放帧真的到了才作废分段气泡、清空流式字段并置 streaming。
    //
    // preserve=true（看门狗那一路）：**不清场**——屏上已经有的正文一个字都不动，重放里的
    // 旧帧按 eventOffset 跳过（lastAppliedOffset），只补新帧。安静期（长工具调用、模型还在想）
    // 触发看门狗时，用户看到的正文不会闪一下。
    const reattach = (preserve = false) => {
      if (stopped || settling || token !== pollToken || !active.value) return
      closeStream()
      clearRetry()
      const seq = ++attachment
      void (async () => {
        await loadQuestions()
        // await 之后重新验身份：已切走 / 已有新连接 / 已结束 → 不得继续开旧流。
        if (stopped || settling || token !== pollToken || !active.value || seq !== attachment) return
        const next = openRunStream(runId)
        es = next
        awaitingReplay = true
        let replayed = false
        // 重放开始：这场 run 的实时段只留 assistant 并就地清空。questions 不清（已答卡的答案
        // 只存在前端，upsertQuestion 按 id 合并）；startedAt 不动（「正在思考 · Ns」不归零）。
        const resetLive = () => {
          for (let i = bubbles.value.length - 1; i >= 0; i--) {
            const x = bubbles.value[i]
            if (x !== assistant && x.role === 'assistant' && x.runId === runId) bubbles.value.splice(i, 1)
          }
          assistant.text = ''
          assistant.reasoning = ''
          delete assistant.board
          delete assistant.usage
          delete assistant.usageUnknown
          delete assistant.tools
          delete assistant.toolsFirst
          assistant.state = 'streaming'
          current = assistant
          sealed = false
          segIndex = 0
          awaitingReplay = false
          // 清场 = 这段正文作废重来，重放从第 1 帧起 → 游标也归零。
          lastAppliedOffset = 0
        }
        next.addEventListener('frame', (ev) => {
          if (!isCurrent(seq, next)) return
          let f: Frame
          try {
            f = JSON.parse((ev as MessageEvent).data) as Frame
          } catch {
            return // 坏 JSON 只丢这一条；收口会从 log 整场重建
          }
          framesSinceTick++
          quietTicks = 0
          watchdogFires = 0
          if (!preserve) {
            if (!replayed) {
              replayed = true
              resetLive()
            }
          } else {
            // 不清场的一路：这条连接是活的（哪怕这一帧是旧帧、下面会被跳过），
            // 屏上的正文不动。
            awaitingReplay = false
          }
          if (f.kind === 'terminal') {
            void settle(f.status ?? 'complete')
            return
          }
          // 见过的 eventOffset 跳过（帧契约自带的去重规则）：看门狗重放时旧帧不再拼第二遍。
          // eventOffset 缺省（写侧不设、读侧注入，理论上总有）时不套去重，照常应用。
          if (typeof f.eventOffset === 'number') {
            if (f.eventOffset <= lastAppliedOffset) return
            lastAppliedOffset = f.eventOffset
          }
          applyFrame(f)
        })
        next.addEventListener('gone', () => {
          if (!isCurrent(seq, next)) return
          void settle(null)
        })
        next.addEventListener('error', () => {
          void onError(seq, next)
        })
      })()
    }

    // onError（D4）：断流不判死。关旧流并让序号失效（挡住浏览器自动重连——它会带
    // Last-Event-ID，与 D3 的整场重放相悖），标 offline，立刻查一次会话状态：
    // run 已结束就收口；没结束就 3 秒后重新接管。
    const onError = async (seq: number, src: EventSource) => {
      if (stopped || settling || token !== pollToken || seq !== attachment || src !== es) return
      closeStream()
      clearRetry()
      attachment++
      const retrySeq = attachment
      current.state = 'offline'
      const probe = await queryStatus()
      if (stopped || settling || token !== pollToken || !active.value) return
      if (retrySeq !== attachment || es !== null) return // 已切走 / 已有新连接
      if (probe === 'settled') {
        void settle(null)
        return
      }
      retryTimer = setTimeout(() => {
        retryTimer = null
        if (stopped || settling || token !== pollToken || !active.value) return
        if (retrySeq !== attachment || es !== null) return
        reattach()
      }, STREAM_RETRY_MS)
    }

    // 状态核对自己走表（D5）：上一拍完成后才排下一拍，查询永不重叠；
    // stopped / settling 之后不再安排新工作。
    const scheduleStatus = () => {
      if (stopped || settling || statusTimer !== null) return
      statusTimer = setTimeout(() => {
        statusTimer = null
        void statusTick()
      }, STATUS_EVERY_MS)
    }
    const statusTick = async () => {
      if (stopped || settling) return
      if (token !== pollToken) {
        stop()
        return
      }
      const probe = await queryStatus()
      if (stopped || settling || token !== pollToken) return
      // 这一拍有没有新帧到过：连不上引擎时，只有「既连不上、这段时间也没帧」才判离线。
      const quiet = framesSinceTick === 0
      framesSinceTick = 0
      if (probe === 'settled') {
        void settle(null)
        return
      }
      if (probe === 'unknown') {
        unknownStreak++
        // 引擎连不上（引擎挂了 / 断网 / 代理断了）：SSE 连接可能半开着、一个 error 都不来，
        // 这时只有状态查询能说明「连不上」。连着两拍都连不上、且这段时间没有帧到过 → 标
        // offline，用户看到「拉不到帧，改看会话状态」；定时器继续，恢复后由下一拍重新接管。
        if (unknownStreak >= 2 && quiet) current.state = 'offline'
      } else {
        unknownStreak = 0
        // 查询通了、run 还在跑，但屏上是 offline（断流后，或刚才连不上）：旧流可能已经死了，
        // 重新接管（D3 从第 1 帧重放）。有重连定时器在等、或新流还没等到第一帧时不重复开。
        if (current.state === 'offline' && retryTimer === null && !awaitingReplay) reattach()
      }
      // 看门狗（半开流）：run 还活着、这一拍也没有新帧到过、而手上这条流还开着——
      // 说明这条流不推帧也不报错（服务端那半边已经死了，中间那层代理却把连接留着）。
      // 这时重放重接管（不清场：屏上的正文不动，旧帧按 eventOffset 跳过，只补新帧）。
      // 安静期（长工具调用、模型还在想）也会走到这里：重放是幂等的，代价只是多一条连接，
      // 所以连着几次没救回来就翻倍退避，别在安静期反复重放。
      if (probe === 'live' && quiet && es !== null && retryTimer === null) {
        quietTicks++
        const limit = Math.min(WATCHDOG_QUIET_TICKS * 2 ** watchdogFires, WATCHDOG_MAX_TICKS)
        if (quietTicks >= limit) {
          quietTicks = 0
          watchdogFires++
          reattach(true)
        }
      } else {
        quietTicks = 0
      }
      scheduleStatus()
    }

    const watcher: Watcher = { detach, reattach, stop }
    // 登记发生在任何 await 之前：watchRun 的入口去重与 stopWatchers 都靠这张表。
    watchers.set(runId, watcher)

    await loadQuestions()
    if (stopped || settling) return done
    if (token !== pollToken) {
      stop()
      return done
    }
    scheduleStatus()
    if (active.value) reattach()
    return done
  }

  // 续跑（doc/30 §8）：接管一场崩溃的 run。
  //
  // 202 = 已有执行者接管并在跑（不等于跑完）。接着**从第 1 帧重放**——
  // seedResume 把 runlive 整个删掉重建了（redisstore.go:102），客户端手上的旧游标
  // 全部作废，带旧游标去接只会接到空。
  //
  // 三个 409 分开处置（doc/30 §10.2），这是最容易做错的地方：
  //   run_alive        → 已经有人在续了（多 tab / 刷新并发）：**不是失败**，跟着重建帧面；
  //   not_resumable    → 这场已定稿或已终止：回 log 收口（多半是别人替它跑完了）；
  //   resume_exhausted → 续跑次数用尽：告诉用户重发，不再给按钮。
  async function resumeRun(b: Bubble) {
    const runId = b.runId
    if (!runId) return
    const token = pollToken
    b.state = 'streaming'
    b.startedAt = Date.now()
    b.text = ''
    b.reasoning = ''
    // resume 帧的 text 是整段正文：续跑把这场收敛成单段（doc/47 §5.5），
    // 旧的实时段由收口时的 runlog 重建，避免「resume 正文 + 旧段」并存。
    for (let i = bubbles.value.length - 1; i >= 0; i--) {
      const x = bubbles.value[i]
      if (x !== b && x.role === 'assistant' && x.runId === runId) bubbles.value.splice(i, 1)
    }
    // 续跑期间会话闸被占着：置忙让队列里的新消息等它收口再投（POST 会撞 409）。
    holdBusy()
    liveRunId.value = runId
    try {
      try {
        await postResume(runId)
      } catch (e) {
        if (token !== pollToken) return
        // 三种 409 按业务码分支（doc/40 §4.2），不再比对文案。
        const code = e instanceof ApiError ? e.code : 0
        if (code === CODE_RUN_ALIVE) {
          // 别人已经在续：跟着重建帧面，不报错。
          await watchRun(runId, b, token)
          return
        }
        if (code === CODE_NOT_RESUMABLE) {
          liveRunId.value = null
          await closeOut(runId, b, null)
          return
        }
        if (code === CODE_RESUME_EXHAUSTED) {
          liveRunId.value = null
          b.state = 'interrupted'
          b.resumable = false
          return
        }
        liveRunId.value = null
        b.state = 'error'
        b.text = e instanceof ApiError ? `续跑失败：${e.message}` : '续跑失败'
        return
      }
      if (token !== pollToken) return
      await watchRun(runId, b, token)
    } finally {
      if (token === pollToken) releaseBusy()
    }
  }

  // 提交等人记录：快捷选项、自由文本、方案批准/驳回都走同一个 answer 端点
  // （doc/47 §5.4）。decision 只给方案行。成功/已被别的入口答过都标 answered；
  // 失败把信封文案留在记录上，不吞。返回是否已收口，调用方据此清掉面板草稿。
  async function answerQuestion(
    q: AskQuestion,
    answer: string,
    decision?: QuestionDecision | 'cancel',
  ): Promise<boolean> {
    if (q.status !== 'pending') return false
    q.error = ''
    try {
      const res = await postAnswer(q.id, answer, decision)
      q.status = 'answered'
      // 安装行的结果由程序在 CAS 之后写回 answer（doc/52 C3），res.answer 就是那句话；
      // 问题/方案行没有这个键，submitted 仍是人提交的原文。
      q.submitted = res.answer ?? answer
      q.decision = decision
      return true
    } catch (e) {
      if (e instanceof ApiError && e.code === CODE_QUESTION_ANSWERED) {
        q.status = 'answered'
        return true
      }
      q.error = e instanceof ApiError ? e.message : '提交失败，请重试'
      return false
    }
  }

  // probeRun：19v6-01 §4 的 `liveRunId` 变空或易主 = 那场 run 已结束（会话占用释放与定稿同笔 PG 事务写入，19v6-03）。
  // 三态：settled / live / unknown（连不上引擎）。unknown 以前被当成「未结束」、收口时机交给
  // frames 自己的错误分支——可 SSE 连接半开着时它一个 error 都不来，页面就永远转圈；
  // 现在 unknown 交给观察者：连着两拍连不上且没有帧到过就标 offline，恢复后重新接管。
  async function probeRun(runId: RunID, token: number): Promise<RunProbe> {
    const sid = sessionId.value
    if (!sid) return 'unknown'
    try {
      const status = await getSession(sid)
      if (token !== pollToken) return 'unknown'
      return status.liveRunId !== runId ? 'settled' : 'live'
    } catch {
      return 'unknown'
    }
  }

  // 收口（doc/19-v6 index 概念表「收口」）：定稿后权威内容以 runlog 为准，按 run 整条替换半截气泡；
  // 拉 log 经过的别人的定稿行顺带补渲染（drainLog）。
  //
  // error / stopped 终态（失败留痕，2026-10-22）：这一轮可能已经说了话、干了活 → 服务端把
  // **已产出的内容**落进了 runlog（半截回答 + 工具行）。所以这里也要拉一次 log：
  //  1) 刷新页面后从历史面重建时，那半截还在（不再"刷新即消失"）；
  //  2) 客户端的 runlogOffset 与服务端对齐，不留游标空洞。
  // 屏上流出来的半截**不替换**（它可能是本轮最后一段、还没进 turn 的流）——只有气泡空着
  // 时才用 log 里的行补上。终态帧是 PG 事务提交后才推的（EndRun → runliveFinish），
  // 所以看到终态帧时 log 里的行已经在库里。
  async function closeOut(runId: RunID, assistant: Bubble, terminalStatus: string | null) {
    if (terminalStatus === 'error' || terminalStatus === 'stopped') {
      const rows = await drainLog(runId, assistant)
      const hit = lastRootAssistant(rows)
      if (hit && !assistant.text) assistant.text = hit.text
      const last = lastRunAssistant(runId) ?? assistant
      last.state = terminalStatus === 'stopped' ? 'stopped' : 'error'
      return
    }
    // 本 tab 亲历的收尾：全程没见过 usage 帧 = 厂商没报账单，标出来（error 态不标——失败气泡本就有说明行）。
    const usageUnknown = !assistant.usage
    const rows = await drainLog(runId, assistant)
    const hit = lastRootAssistant(rows)
    if (hit) {
      // 历史真源里也带账单（doc/27 §4b）与分段（doc/47 §5.5）：整场按行重放，实时段全部作废。
      await rebuildRunBubbles(runId, rows, assistant, usageUnknown)
      return
    }
    // 没有定稿行。三种收尾在 log 里长得一样（都没有 assistant 行），靠 run 的状态分辨：
    //   interrupted = 崩了、但账本还在 → 这场能被接管（doc/30 §8），**不是失败**；
    //   stopped    = 用户停的 → 保留半截；
    //   别的        = 真失败。
    // 先问单场 run：它给的是派生状态（running + 租约过期 → interrupted），比
    // getSession 的 lastRunStatus 更准（后者说的是「最新一场」，未必是本场）。
    const last = lastRunAssistant(runId) ?? assistant
    const st = await getRun(runId).catch(() => null)
    if (st && st.status === 'interrupted') {
      last.state = 'interrupted'
      last.resumable = st.resumable
      return
    }
    // error 收尾与 stopped 收尾在 log 里长得一样（都没有 assistant 行）——
    // 查 getSession 的 lastRunStatus 分辨「已停止」与「失败」，猜不出来才转错误。
    const sid = sessionId.value
    if (sid) {
      try {
        if ((await getSession(sid)).lastRunStatus === 'stopped') {
          last.state = 'stopped'
          return
        }
      } catch {
        // 引擎不可达：按失败收口（原语义），不为此加重试
      }
    }
    last.state = 'error'
  }

  // lastRunAssistant 取这场 run 屏上的最后一条 assistant 气泡（分段后一个 run 可能有多条）。
  function lastRunAssistant(runId: RunID): Bubble | undefined {
    for (let i = bubbles.value.length - 1; i >= 0; i--) {
      const b = bubbles.value[i]
      if (b.role === 'assistant' && b.runId === runId) return b
    }
    return undefined
  }

  // lastRootAssistant 取本 run 的 root 定稿行（子代理终稿行 agent 非空，不算）。
  function lastRootAssistant(rows: Row[]): Row | null {
    for (let i = rows.length - 1; i >= 0; i--) {
      const r = rows[i]
      if (r.role === 'assistant' && !r.agent) return r
    }
    return null
  }

  // rebuildRunBubbles 把一场 run 的 runlog 行重放成气泡，替换屏上的实时段（doc/47 §5.5）。
  // 历史路径与收口共用同一套规则，保证「跑完的样子 = 刷新后的样子」。
  async function rebuildRunBubbles(
    runId: RunID,
    rows: Row[],
    assistant: Bubble,
    usageUnknown: boolean,
  ) {
    const token = pollToken
    // 问题真源：pending / answered 都画（answered 才有答案气泡）；stale 不画。
    const liveQuestions = bubbles.value
      .filter((b) => b.runId === runId && b.role === 'assistant')
      .flatMap((b) => b.questions ?? [])
    let questions: AskQuestion[] | null = null
    try {
      questions = (await getQuestions(runId))
        .filter((r) => r.status !== 'stale')
        .map(questionFromRow)
    } catch {
      // 拉不到就沿用屏上已有的（本 tab 亲历的问题卡不能因一次抖动消失）。
    }
    if (token !== pollToken) return

    const built: Bubble[] = []
    for (const r of rows) {
      if (!isChatRow(r)) continue
      // 自己乐观渲染过的 user 气泡已经在了，不再重复建。
      if (r.role === 'user' && r.messageId && renderedMessageIds.has(r.messageId)) continue
      built.push(...rowBubbles(r))
    }
    if (usageUnknown) {
      const last = [...built].reverse().find((b) => b.role === 'assistant')
      if (last && !last.usage) last.usageUnknown = true
    }
    for (const q of questions ?? liveQuestions) {
      const target = pickQuestionTarget(built, runId, q.toolCallId)
      if (target) upsertQuestion(target, q)
    }

    const idx = bubbles.value.indexOf(assistant)
    const insertAt = idx >= 0 ? idx : bubbles.value.length
    const removedBefore = bubbles.value
      .slice(0, insertAt)
      .filter((b) => b.role === 'assistant' && b.runId === runId).length
    const remaining = bubbles.value.filter((b) => !(b.role === 'assistant' && b.runId === runId))
    remaining.splice(Math.max(0, insertAt - removedBefore), 0, ...built)
    bubbles.value = remaining
    // 工具行重挂到重建后的第一段（数组已换，attachToolRow 读到的是新的响应式元素）。
    for (const r of rows) {
      if (!isChatRow(r)) {
        attachToolRow(r)
        attachFileRefRow(r)
      }
    }
  }

  // 从对齐游标续拉 log 直到追平（空批 = 追平），这正是 19v6-02 第 4 步的「回第 2 步拉一次 log」：
  // 游标经过的**别人的**定稿行不能白过——不是本 tab 的就当场补渲染（多 tab/他端投递的整轮
  // 借此进列表）；本 tab 乐观渲染过的 user 行按 messageId 认出跳过（气泡早就在）；本场 run
  // 的全部行原样返回，交给 closeOut 重放成段（doc/47 §5.5）。
  async function drainLog(runId: RunID, assistant: Bubble): Promise<Row[]> {
    const token = pollToken
    const sid = sessionId.value
    if (!sid) return []
    const runRows: Row[] = []
    let ownUserOffset = 0
    const foreign: Row[] = []
    for (;;) {
      if (token !== pollToken) return []
      const resp = await getLog(sid, runlogOffset)
      if (token !== pollToken) return []
      for (const r of resp.rows) {
        if (r.runId === runId) {
          // 本场 run 的行（user / assistant / 工具账本）：全部交给收口重放，不在 drain 里画。
          runRows.push(r)
          if (r.role === 'user' && r.messageId && renderedMessageIds.has(r.messageId)) {
            ownUserOffset = r.runlogOffset ?? 0
            noteRendered(r)
            backfillOwnUserMedia(r)
          }
          continue
        }
        if (r.role === 'user' && r.messageId && renderedMessageIds.has(r.messageId)) {
          // 自己的 user 行：气泡早渲染过，但「最老已渲染」的记账仍要含它——否则 atStart 撒谎，
          // 翻页会把这两行当没渲染过的再拉一遍、画成两份。带图投递在这里按服务端真源
          // 回填媒体（乐观气泡当时只有文字，path/sha 由服务端铸出）。
          ownUserOffset = r.runlogOffset ?? 0
          noteRendered(r)
          backfillOwnUserMedia(r)
        } else {
          foreign.push(r)
        }
      }
      const advanced = resp.nextOffset > runlogOffset
      runlogOffset = resp.nextOffset
      if (!advanced) break
    }
    if (token !== pollToken) return []
    renderForeign(foreign, assistant, ownUserOffset)
    return runRows
  }

  // 切换工作区后调用：清掉屏幕上的气泡，再按新工作区自己的会话键重拉。不删其他工作区记下的会话。
  async function showTenantSession() {
    pollToken++
    stopWatchers()
    sessionId.value = null
    pending.value = []
    bubbles.value = []
    draft.value = ''
    attachments.value = []
    resetBusy()
    liveRunId.value = null
    loadingOlder.value = false
    renderedMessageIds.clear()
    pendingTools.clear()
    questionsLoaded.clear()
    runlogOffset = 0
    oldestOffset = 0
    atStart.value = true
    await reconcile()
  }

  // reconcile（19v6-02 四步）：查状态 → 窗口化补历史 → 有活 run 则 frames(0) 重建半截气泡。
  // 返回是否真的打开了一场会话（项目页「打开」据此判断，失败时对话页保持空）。
  async function reconcile(id?: SessionID): Promise<boolean> {
    sessionGone.value = ''
    // 连点防护：openSession/showTenantSession/newSession 都会 pollToken++ 后清空气泡，
    // 中途进来的那次 reconcile 必须在每个 await 之后认令牌失效就退场，否则历史会重复渲染。
    const token = pollToken
    // 当前项目按当前租户的存储重读：登录/切租户后不能留着上一个租户的项目 id。
    // 后台实例不读这个键——它属于用户正在看的那个实例。
    if (active.value) activeWorkspaceId.value = readStoredWorkspace()
    const sid = id ?? readStoredSession()
    if (!sid) return false
    let status
    try {
      status = await getSession(sid)
    } catch (e) {
      if (token !== pollToken) return false
      if (isNotFound(e)) dropSession()
      return false
    }
    if (token !== pollToken) return false
    sessionId.value = sid
    // 打开已有会话时当前项目跟着它走：之后「新对话」自然落在同一个项目。
    if (status.workspaceId) setActiveWorkspace(status.workspaceId)
    runlogOffset = Math.max(0, status.runlogOffset - HISTORY_WINDOW)
    let resp = await getLog(sid, runlogOffset)
    if (token !== pollToken) return false
    // 窗口起点正切在一次调用与它的回执之间时，那张工具卡会缺参数：
    // 先往更早再挪一页重拉，直到本批不再有找不到调用行的回执（0 是尽头）。
    while (hasUnpairedToolResult(resp.rows) && runlogOffset > 0) {
      runlogOffset = Math.max(0, runlogOffset - PAGE)
      resp = await getLog(sid, runlogOffset)
      if (token !== pollToken) return false
    }
    for (;;) {
      if (resp.rows.length === 0) break
      appendRows(resp.rows)
      runlogOffset = resp.nextOffset
      resp = await getLog(sid, runlogOffset)
      if (token !== pollToken) return false
    }
    liveRunId.value = status.liveRunId ?? null
    if (status.liveRunId) {
      // 本实例已经有一个观察者在跟这场 run（登录后立刻发消息时，authState 观察者还会再 reconcile
      // 一次），或者正有一条投递在飞（runId 还没回来）——这一轮已经在自己的轨道上。
      // 再起一个观察者会把同一轮画两份（用户会看到同一场对话出现两条、提问翻页器数出 2/2）。
      if (!watchers.has(status.liveRunId) && delivering === 0) {
        const assistant = push({ key: `${status.liveRunId}:live`, runId: status.liveRunId, role: 'assistant', text: '', state: 'streaming', startedAt: Date.now() })
        void watchRun(status.liveRunId, assistant, token)
      }
    } else if (status.lastRunStatus === 'interrupted' && status.lastRunId) {
      // 崩了、但账本还在：这场 run 可以被接管（doc/30 §8）。气泡正文先空着——
      // 崩溃前已产出的正文在账本里，点「继续」后随 resume 帧一起回来（doc/30 §8.3）。
      // 这里不占闸：闸空（liveRunId 为空）正是「执行者没了」的样子。
      const assistant = push({
        key: `${status.lastRunId}:live`,
        runId: status.lastRunId,
        role: 'assistant',
        text: '',
        state: 'interrupted',
      })
      void markResumable(assistant)
    } else if ((status.lastRunStatus === 'stopped' || status.lastRunStatus === 'error') && status.lastRunId) {
      // 停止/失败在 log 里都不留 assistant 行（closeOut 的收尾注释）——只认 live 与 interrupted 的话，
      // 刷新后这一轮等于「没发生过」，用户会以为没发出去、重发一遍。
      // 有定稿行就不补：那是真跑完了（比如停之前已经收到结果），补一条空气泡反而多出个假失败。
      const lastRunId = status.lastRunId
      if (!bubbles.value.some((b) => b.runId === lastRunId && b.role === 'assistant')) {
        push({
          key: `${lastRunId}:live`,
          runId: lastRunId,
          role: 'assistant',
          text: '',
          state: status.lastRunStatus === 'stopped' ? 'stopped' : 'error',
        })
      }
    }
    return true
  }

  // 还能不能续：问单场 run 的派生状态。次数用尽时 resumable=false——
  // 那时不该给一个点了必然 409 的按钮，而是提示重新发一条（doc/30 §8.2 的 409 resume_exhausted）。
  async function markResumable(b: Bubble) {
    if (!b.runId) return
    try {
      b.resumable = (await getRun(b.runId)).resumable
    } catch {
      b.resumable = false
    }
  }

  // attachToolRow 把一条工具账本行叠到它那场的第一条 assistant 气泡上（按 runId 找）。
  // 气泡还没出现就排队（翻页/首次渲染的顺序里 tool 行在前）。多段 run 里工具卡统一挂第一段
  // （doc/47 §5.5）：工具行的位置不随提问分段漂移。
  function attachToolRow(r: Row) {
    const ev = toolRowEvent(r)
    if (!ev) return
    for (const b of bubbles.value) {
      if (b.role === 'assistant' && b.runId === r.runId) {
        // 翻页时气泡已经建好（行序被拆开处理），只能按 offset 判断先后：工具行更早 → 卡片在上。
        if ((r.runlogOffset ?? 0) > 0 && b.logOffset !== undefined && (r.runlogOffset ?? 0) < b.logOffset) {
          b.toolsFirst = true
        }
        mergeTool(b, ev)
        return
      }
    }
    const q = pendingTools.get(r.runId)
    if (q) q.push(ev)
    else pendingTools.set(r.runId, [ev])
  }

  function flushPendingTools(b: Bubble) {
    if (b.role !== 'assistant' || !b.runId) return
    const q = pendingTools.get(b.runId)
    if (!q) return
    pendingTools.delete(b.runId)
    // 行到了、气泡还没建：这些工具行的 offset 全在这场的正文行之前 → 卡片画在正文上方。
    b.toolsFirst = true
    for (const ev of q) mergeTool(b, ev)
  }

  // file_ref 行先于交付 run 的正文行落库：气泡还没建就排队，建第一段时挂上去
  // （与 pendingTools 同一收法；一场交付 run 至多一个文件引用）。
  const pendingFileRefs = new Map<RunID, FileRef>()

  function attachFileRefRow(r: Row) {
    const ref = fileRefRowEvent(r)
    if (!ref) return
    for (const b of bubbles.value) {
      if (b.role === 'assistant' && b.runId === r.runId) {
        b.fileRef = ref
        return
      }
    }
    pendingFileRefs.set(r.runId, ref)
  }

  function flushPendingFileRef(b: Bubble) {
    if (b.role !== 'assistant' || !b.runId) return
    const ref = pendingFileRefs.get(b.runId)
    if (!ref) return
    pendingFileRefs.delete(b.runId)
    b.fileRef = ref
  }

  // runlog 同时是工具执行账本（tool_call / tool_result），气泡只收对话两角色——
  // 账本行留在库里和模型输入里，不上对话页面。
  type ChatRow = Row & { role: 'user' | 'assistant' }

  function isChatRow(r: Row): r is ChatRow {
    return r.role === 'user' || r.role === 'assistant'
  }

  // splitRowText 按 segments 的 rune 偏移把一行正文切成多段（doc/47 §5.5）。
  // 用 Array.from 按 code point 切：后端 offset 是 Go rune 数，中文/emoji 不会切坏；
  // 没有 segments 的行原样一段。
  function splitRowText(text: string, segments?: Row['segments']): string[] {
    if (!segments?.length) return [text]
    const chars = Array.from(text)
    const parts: string[] = []
    let prev = 0
    for (const seg of segments) {
      const end = Math.max(prev, Math.min(chars.length, seg.end))
      parts.push(chars.slice(prev, end).join(''))
      prev = end
    }
    parts.push(chars.slice(prev).join(''))
    return parts
  }

  // 历史里的问答档案：问题/答案的真源是 run_questions（doc/47 §5.5），runlog 只给切点。
  // 按 run 拉一次、按 toolCallId 挂回分段气泡；拉不到就不画空壳（与 install 行同原则）。
  async function loadRunQuestions(runIDs: Iterable<RunID>) {
    const token = pollToken
    for (const runId of runIDs) {
      if (questionsLoaded.has(runId)) continue
      questionsLoaded.add(runId)
      try {
        const rows = await getQuestions(runId)
        if (token !== pollToken) return
        for (const row of rows) {
          if (row.status === 'stale') continue
          attachQuestionRow(row)
        }
      } catch {
        // 网络/引擎抖动：允许下次窗口重试。
        questionsLoaded.delete(runId)
      }
    }
  }

  // pickQuestionTarget 找问题卡该挂的气泡：优先按 segments 的 toolCallId 精确配对，
  // 老数据（没有 segments）退回这场的第一条 assistant 气泡。
  function pickQuestionTarget(list: Bubble[], runId: RunID, toolCallId?: string): Bubble | undefined {
    if (toolCallId) {
      const exact = list.find(
        (b) => b.role === 'assistant' && b.runId === runId && b.segmentCallId === toolCallId,
      )
      if (exact) return exact
    }
    return list.find((b) => b.role === 'assistant' && b.runId === runId)
  }

  // attachQuestionRow 把问题行挂回它的段（历史路径）。
  function attachQuestionRow(row: QuestionRow) {
    const target = pickQuestionTarget(bubbles.value, row.runId, row.toolCallId)
    if (target) upsertQuestion(target, questionFromRow(row))
  }

  // 一条 log 行 → 气泡（含提问时可能多段），并记账「最老已渲染 offset」（loadOlder 的翻页基准）。
  function rowBubbles(r: ChatRow): Bubble[] {
    noteRendered(r)
    // 先按原始正文切段、再逐段解析媒体占位行——否则剥掉占位行后偏移就对不上了。
    const parts = r.role === 'assistant' ? splitRowText(r.text, r.segments) : [r.text]
    const out: Bubble[] = []
    for (let i = 0; i < parts.length; i++) {
      const { media, display } = parseMedia(parts[i])
      const last = i === parts.length - 1
      out.push({
        key: i === 0 ? `log:${r.runlogOffset}` : `log:${r.runlogOffset}:${i}`,
        runId: r.runId,
        role: r.role,
        text: display,
        media: media.length ? media : undefined,
        state: 'done',
        // 账单是整场 run 的：挂在最后一段（页面底部），不在中段重复。
        usage: last ? r.usage : undefined,
        logOffset: r.runlogOffset,
        segmentCallId: r.segments?.[i]?.toolCallId,
        // 空段只在真被切开时存在（无提问的行不会因空正文被当成空段）。
        empty: parts.length > 1 && display === '' && media.length === 0 ? true : undefined,
      })
    }
    // 工具行先于正文行落库：挂到这场的第一段（doc/47 §5.5，工具卡位置不因分段改变）。
    flushPendingTools(out[0])
    flushPendingFileRef(out[0])
    return out
  }

  // 收口时认出自己的 user 行，按服务端真源回填乐观气泡的媒体与正文。
  function backfillOwnUserMedia(r: Row) {
    const { media, display } = parseMedia(r.text)
    if (!media.length) return
    const b = bubbles.value.find((x) => x.key === `${r.messageId}:user`)
    if (!b) return
    b.media = media
    b.text = display
  }

  function noteRendered(r: Row) {
    const off = r.runlogOffset ?? 0
    if (off > 0 && (oldestOffset === 0 || off < oldestOffset)) oldestOffset = off
    atStart.value = oldestOffset <= 1
  }

  // 别人的定稿行按日志顺序落位：早于本 tab 本轮 user 行的插到本轮那对气泡之前——与刷新后
  // reconcile 重放出的全量顺序一致，不让「刚补上的整轮」排在自己新消息后面；晚于它的
  // （收口检测与拉 log 之间别人的投递，竞态窗口）紧跟本轮气泡之后、排队气泡之前。
  function renderForeign(rows: Row[], assistant: Bubble, ownUserOffset: number) {
    for (const r of rows) {
      if (!isChatRow(r)) {
        attachToolRow(r)
        attachFileRefRow(r)
        continue
      }
      const idx = bubbles.value.indexOf(assistant)
      if (idx < 0) return // 列表已被 newSession 清空，整批作废
      const before = ownUserOffset > 0 && (r.runlogOffset ?? 0) < ownUserOffset
      const built = rowBubbles(r)
      bubbles.value.splice(Math.max(0, before ? idx - built.length : idx + 1), 0, ...built)
    }
  }

  function appendRows(rows: Row[]) {
    const runsWithQuestions = new Set<RunID>()
    for (const r of rows) {
      if (isChatRow(r)) {
        // 自己乐观渲染过的 user 行已经画在屏上了：中途 reconcile（登录观察者与首条消息赛跑）
        // 重放历史时不能再画一遍，否则同一句话出现两条。记账（最老已渲染 offset）仍要含它。
        if (r.role === 'user' && r.messageId && renderedMessageIds.has(r.messageId)) {
          noteRendered(r)
        } else {
          for (const b of rowBubbles(r)) push(b)
        }
      } else {
        attachToolRow(r)
        attachFileRefRow(r)
      }
      if (r.segments?.length || (r.role === 'tool_call' && isWaitToolRow(r))) runsWithQuestions.add(r.runId)
    }
    // 历史里的问答档案：问题/答案的真源是 run_questions（doc/47 §5.5），runlog 只给切点。
    void loadRunQuestions(runsWithQuestions)
  }

  // 翻页：临时游标只用于这一次请求，拉完 prepend，**不回退对齐游标**（19v6-02「两种游标别混」）。
  // 批被 W 截断时按 nextOffset 续拉补齐（19v6-01 §3：「客户端从它继续拉即补齐」）。
  // 窗口里可能整块都是工具账本行（气泡不画它们）；这一页没捞到任何对话行时，
  // 把窗口继续往更早移，直到捞到一页或到达会话开头——否则「上滚」会卡在工具块前面。
  async function loadOlder() {
    const sid = sessionId.value
    if (!sid || loadingOlder.value || atStart.value) return
    loadingOlder.value = true
    try {
      let upper = oldestOffset
      let floor = Math.max(0, upper - 1 - PAGE)
      const collected: ChatRow[] = []
      // 工具账本行也收：它们属于这一页里某场的 assistant 气泡（doc/59 的工具卡）。
      // 它们不计入「这一页有没有对话行」的判断——账本行不能把翻页卡住。
      const collectedTools: Row[] = []
      for (;;) {
        const windowRows: ChatRow[] = []
        const windowTools: Row[] = []
        for (let from = floor; ; ) {
          const resp = await getLog(sid, from)
          for (const r of resp.rows) {
            if ((r.runlogOffset ?? 0) >= upper) continue
            if (isChatRow(r)) windowRows.push(r)
            else if (r.role === 'tool_call' || r.role === 'tool_result' || r.role === 'file_ref') windowTools.push(r)
          }
          const advanced = resp.nextOffset > from
          from = resp.nextOffset
          if (!advanced || from >= upper) break
        }
        // 窗口是从新到旧依次处理的：更早的一窗要放在已收集的前面。
        collected.unshift(...windowRows)
        collectedTools.unshift(...windowTools)
        // 这一页有回执的调用行还在更早时，也再扩一页——理由同 reconcile。
        if (collected.length && !hasUnpairedToolResult(collectedTools)) break
        if (floor === 0) break
        upper = floor
        floor = Math.max(0, upper - 1 - PAGE)
      }
      if (collected.length) {
        const built: Bubble[] = []
        const runsWithQuestions = new Set<RunID>()
        for (const r of collected) {
          built.push(...rowBubbles(r))
          if (r.segments?.length) runsWithQuestions.add(r.runId)
        }
        bubbles.value.unshift(...built)
        for (const r of collectedTools) {
          attachToolRow(r)
          attachFileRefRow(r)
          if (isWaitToolRow(r)) runsWithQuestions.add(r.runId)
        }
        void loadRunQuestions(runsWithQuestions)
        oldestOffset = collected[0].runlogOffset ?? oldestOffset
      }
      atStart.value = oldestOffset <= 1
    } finally {
      loadingOlder.value = false
    }
  }

  // 丢弃这个实例（会话被删 / 换租户 / 超上限淘汰）：停观察者、清队列；气泡随实例一起丢。
  function dispose() {
    pollToken++
    stopWatchers()
    pending.value = []
    pendingTools.clear()
    questionsLoaded.clear()
    resetBusy()
    liveRunId.value = null
    loadingOlder.value = false
  }

  function newSession() {
    pollToken++
    stopWatchers()
    dropSession()
    pending.value = []
    bubbles.value = []
    draft.value = ''
    attachments.value = []
    resetBusy()
    liveRunId.value = null
    renderedMessageIds.clear()
    pendingTools.clear()
    questionsLoaded.clear()
    sessionGone.value = ''
  }

  return {
    sessionId, bubbles, draft, attachments, busy, liveRunId, pending, loadingOlder, atStart,
    activeWorkspaceId, sessionGone, active, networkMode,
    send, reconcile, loadOlder, newSession, showTenantSession, resumeRun, probeLive,
    setActiveWorkspace, setNetworkMode, openSession, closeOnDeleted, answerQuestion,
    setActive, dispose,
  }
}

// 409 = 闸被占（19v6-01 §1），处置是排队；404 找不到这场会话（112001）= 本地 sid 已成僵尸，处置是懒建重投。
// 只认业务码不认 HTTP 状态：500 与 404 都可能是别的原因（doc/40 §4）。
function isBusy(e: unknown): boolean {
  return e instanceof ApiError && e.code === CODE_SESSION_RUNNING
}

function isNotFound(e: unknown): boolean {
  return e instanceof ApiError && e.code === CODE_SESSION_MISSING
}

// 落点项目已被删（114001）：postRuns 带 workspaceId 的预检挡下的就是这个。
function isWorkspaceMissing(e: unknown): boolean {
  return e instanceof ApiError && e.code === CODE_WORKSPACE_MISSING
}

function sleep(ms: number) {
  return new Promise((r) => setTimeout(r, ms))
}
