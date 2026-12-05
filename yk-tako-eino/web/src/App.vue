<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowReactive, shallowRef, watch } from 'vue'
import { useChat, type AskQuestion, type Bubble, type ToolCard } from './chat'
import { MAX_CHATS, pickEviction } from './chatpool'
import {
  ApiError,
  CODE_FLOW_NET_APPROVAL_DECIDED,
  CODE_FLOW_NET_APPROVAL_MISSING,
  createWorkspace as createWorkspaceApi,
  deleteSession,
  deleteWorkspace,
  getDialogueRetrievalStatus,
  getNotification,
  getOrchestration,
  getSessionSubagents,
  getTaskAttention,
  listSessions,
  listWorkspaces,
  mediaUrl,
  patchSessionIcon,
  patchWorkspaceIcon,
  sortWorkspacesForDisplay,
  stopRun,
  type AttentionItem,
  type MediaRef,
  type NetworkMode,
  type RunID,
  type SessionID,
  type SessionListItem,
  type SkillPreviewSource,
  type SubagentItem,
  type Usage,
  type Workspace,
} from './api'
import {
  decideFlowNetApproval,
  listFlowNetApprovals,
  type FlowNetApprovalItem,
} from './flowApi'
import { MD_BODY_CLASS, renderSafe } from './markdown'
import Configure from './Configure.vue'
import ChatDock from './ChatDock.vue'
import ConfirmDialog from './ConfirmDialog.vue'
import CreateProjectDialog from './CreateProjectDialog.vue'
import ProjectDiagnosticsView from './ProjectDiagnosticsView.vue'
import FlowDock from './FlowDock.vue'
import FlowNotifications, { FlowWaitingNotice, type FlowWaitingNoticeItem } from './FlowNotifications.vue'
import InviteLanding from './InviteLanding.vue'
import PlanDoc from './PlanDoc.vue'
import PendingInvites from './PendingInvites.vue'
import ProjectsView from './ProjectsView.vue'
import RunChangedFiles from './RunChangedFiles.vue'
import SkillInstallCard from './SkillInstallCard.vue'
import SkillsView from './SkillsView.vue'
import TasksView from './TasksView.vue'
import ToolsView from './ToolsView.vue'
import TreeContextMenu from './TreeContextMenu.vue'
import { authBooted, authExpired, authFetch, authState, bootAuth, loginWithPassword, logout as authLogout, switchTenant, tenantState } from './auth'
import { onMutation, ensureEventStream, closeEventStream, onEventStreamOpen, broadcastMutation } from './mutation'

type Page = 'chat' | 'projects' | 'tasks' | 'skills' | 'tools' | 'agents' | 'team' | 'diagnostics'

const directDiagnostic = location.pathname === '/diagnostics'

// 诊断页固定的项目：右键「项目诊断」就地换项目时只改它和 URL，不重挂页面。
const diagnosticWorkspaceId = ref(new URLSearchParams(location.search).get('workspaceId')?.trim() ?? '')
function setDiagnosticWorkspace(id: string) {
  diagnosticWorkspaceId.value = id
  const params = new URLSearchParams(location.search)
  params.set('workspaceId', id)
  history.replaceState(null, '', `${location.pathname}?${params}`)
}

function readPage(): Page {
  if (directDiagnostic) return 'diagnostics'
  const saved = sessionStorage.getItem('tako.page')
  return saved === 'projects' ||
    saved === 'tasks' ||
    saved === 'skills' ||
    saved === 'tools' ||
    saved === 'agents' ||
    saved === 'team'
    ? saved
    : 'chat'
}

function tokenFromLocation(): string {
  const prefix = '/invite/'
  if (!location.pathname.startsWith(prefix)) return ''
  return decodeURIComponent(location.pathname.slice(prefix.length).replace(/\/+$/, ''))
}

const inviteToken = ref(tokenFromLocation())
function leaveInvite() {
  history.replaceState(null, '', '/')
  inviteToken.value = ''
}

const page = ref<Page>(readPage())
watch(page, (value) => {
  if (!directDiagnostic) sessionStorage.setItem('tako.page', value)
})
const configPage = computed<'agents' | 'team'>(() => (page.value === 'team' ? 'team' : 'agents'))

type ChatInstance = ReturnType<typeof useChat>

// 多会话并发（doc/60）：每个打开过的会话一个 useChat 实例，切走只是换 activeChat，
// 旧实例的观察者、草稿、排队、游标都留在原地。模板与旧逻辑继续用同名变量，读写都落到 activeChat。
const chatList = shallowReactive<ChatInstance[]>([])
const activeChat = shallowRef<ChatInstance>(useChat())
chatList.push(activeChat.value)
// 实例最后被激活的时刻：上限淘汰按它挑「最久没看」的（A4）。
const lastSeen = new WeakMap<ChatInstance, number>()

const sessionId = computed(() => activeChat.value.sessionId.value)
const bubbles = computed(() => activeChat.value.bubbles.value)
const attachments = computed(() => activeChat.value.attachments.value)
const pending = computed(() => activeChat.value.pending.value)
const loadingOlder = computed(() => activeChat.value.loadingOlder.value)
const atStart = computed(() => activeChat.value.atStart.value)
const busy = computed(() => activeChat.value.busy.value)
// 这一页能不能叫停：本实例在跑（busy），或者服务端说这场会话有活 run（可能是别的 tab/端发起的）。
// 只看 busy 会漏掉后一种——用户看到的正是「当前会话在跑，却找不到停止按钮」。
const canStop = computed(
  () =>
    !!activeChat.value.liveRunId.value ||
    bubbles.value.some((b) => (b.state === 'streaming' || b.state === 'offline') && !!b.runId),
)
// 流式反馈（A1）：只在有活气泡时跑 1s 时钟，给「正在思考 · Ns」「执行中 · Ns」计秒。
// 没有活气泡（翻历史、收口后）立刻停表——否则整页每秒白重渲染一次。
const statusNow = ref(Date.now())
let statusClock: number | undefined
const hasLiveBubble = computed(() => bubbles.value.some((b) => b.state === 'streaming' || b.state === 'offline'))
watch(
  hasLiveBubble,
  (live) => {
    if (live && statusClock === undefined) {
      statusNow.value = Date.now()
      statusClock = window.setInterval(() => {
        statusNow.value = Date.now()
      }, 1000)
    } else if (!live && statusClock !== undefined) {
      window.clearInterval(statusClock)
      statusClock = undefined
    }
  },
  { immediate: true },
)
const activeWorkspaceId = computed(() => activeChat.value.activeWorkspaceId.value)
const sessionGone = computed(() => activeChat.value.sessionGone.value)
const draft = computed({
  get: () => activeChat.value.draft.value,
  set: (value: string) => {
    activeChat.value.draft.value = value
  },
})

const send = () => activeChat.value.send()
const loadOlder = () => activeChat.value.loadOlder()
const reconcile = () => activeChat.value.reconcile()
const resumeRun = (b: Bubble) => activeChat.value.resumeRun(b)
const answerQuestion = (q: AskQuestion, answer: string, decision?: 'approve' | 'revise' | 'cancel') =>
  activeChat.value.answerQuestion(q, answer, decision)
const setActiveWorkspace = (id: string | null) => activeChat.value.setActiveWorkspace(id)
const setNetworkMode = (mode: NetworkMode) => activeChat.value.setNetworkMode(mode)
const networkMode = computed(() => activeChat.value.networkMode.value)
const showTenantSession = () => activeChat.value.showTenantSession()

// 丢实例：停观察者、清队列、移出池。只给「切走空白实例 / 会话被删 / 换租户 / 超上限」用。
function dropChat(c: ChatInstance) {
  c.setActive(false)
  c.dispose()
  const i = chatList.indexOf(c)
  if (i >= 0) chatList.splice(i, 1)
  lastSeen.delete(c)
}

// 超过上限时淘汰「有 sid、不在跑、没草稿、最久没看」的实例；没有可淘汰的就先留着。
function enforceCap() {
  while (chatList.length > MAX_CHATS) {
    const entries = chatList.map((c) => ({
      sessionId: c.sessionId.value,
      busy: c.busy.value,
      dirty: c.draft.value.trim() !== '' || c.attachments.value.length > 0,
      lastActiveAt: lastSeen.get(c) ?? 0,
    }))
    const i = pickEviction(entries, MAX_CHATS, chatList.indexOf(activeChat.value))
    if (i < 0) return
    dropChat(chatList[i])
  }
}

// 切到指定实例。空白实例没有回到它的入口（无 sid、侧栏不列），切走即丢弃，不留在后台当幽灵。
function activate(next: ChatInstance) {
  const prev = activeChat.value
  if (prev === next) {
    lastSeen.set(next, Date.now())
    return
  }
  prev.setActive(false)
  next.setActive(true)
  activeChat.value = next
  lastSeen.set(next, Date.now())
  if (!prev.sessionId.value) dropChat(prev)
  enforceCap()
}

// 打开某场会话：本 tab 已经开着就只切过去（保留草稿/排队/正在流的气泡），否则新建实例拉一次。
async function openChat(id: string) {
  let inst = chatList.find((c) => c.sessionId.value === id)
  if (!inst) {
    inst = useChat()
    chatList.push(inst)
  }
  activate(inst)
  if (inst.sessionId.value !== id) await inst.openSession(id as SessionID)
  await nextTick()
  await fillOlderUntilScrollable()
  scrollBottom()
}

// 新对话：有 sid 的当前实例留后台继续跑；当前是空白实例时，activate 会把它丢掉（草稿按确认框的约定已确认丢弃）。
function startNewChat(workspaceId?: string | null) {
  const landing = workspaceId !== undefined ? workspaceId : activeChat.value.activeWorkspaceId.value
  const next = useChat()
  next.setActiveWorkspace(landing)
  chatList.push(next)
  activate(next)
  page.value = 'chat'
  focusComposer()
}

// 换租户 / 退出：本 tab 的旧会话全部作废，换一份干净实例。
function resetAllChats() {
  for (const c of [...chatList]) dropChat(c)
  const fresh = useChat()
  chatList.push(fresh)
  activeChat.value = fresh
  lastSeen.set(fresh, Date.now())
}

// —— 等人面板（doc/47 §5.2，2026-10-23 按 kimi 交互重做）——
// 待答记录可能不止一条（驳回方案后模型会重新提交；并行 ask_user 也会有多条），
// 面板按 pending 排序展示，默认停在最新一条。
//
// 「这一轮还活着」的判定（doc/47 第 5.5 节分段）：question 帧会把当前段封成 state=done，
// 同 run 继续在下一段 streaming。若只认 streaming/offline，封口段上的 pending 问题会被丢掉，
// 底部「需要你确认」面板不出现，只剩工具卡一直「执行中 · Ns」——人点气泡里的编号选项也没用
// （那只是档案，不是提交口）。因此：同 run 任一气泡仍在 streaming/offline，或会话闸上还有
// liveRunId，则该 run 所有 pending 问题都进面板。整场真正收口后 live 气泡与 liveRunId 都没了，
// 才不再顶输入框（避免别的端停掉后 pending 行永远占坑）。
const pendingAsks = computed(() => {
  const liveRuns = new Set<string>()
  for (const b of bubbles.value) {
    if ((b.state === 'streaming' || b.state === 'offline') && b.runId) {
      liveRuns.add(b.runId)
    }
  }
  const gateLive = activeChat.value.liveRunId.value
  if (gateLive) liveRuns.add(gateLive)
  const out: { bubble: Bubble; q: AskQuestion }[] = []
  for (const b of bubbles.value) {
    const runLive =
      b.state === 'streaming' ||
      b.state === 'offline' ||
      (!!b.runId && liveRuns.has(b.runId))
    if (!runLive) continue
    for (const q of b.questions ?? []) {
      if (q.status === 'pending') out.push({ bubble: b, q })
    }
  }
  return out
})
const askIndex = ref(0)
const ask = computed(() => pendingAsks.value[Math.min(askIndex.value, pendingAsks.value.length - 1)] ?? null)
// 面板的草稿/选中/编辑态只属于当前这一条：换条就清空（对话数据里不存 UI 状态）。
const askPick = ref(-1)
const askDraft = ref('')
const askMode = ref<'answer' | 'edit' | 'revise'>('answer')
const askBusy = ref(false)
const askEl = ref<HTMLElement | null>(null)
const askTextEl = ref<HTMLTextAreaElement | null>(null)

watch(
  () => pendingAsks.value.length,
  (n, prev) => {
    if (n > prev) askIndex.value = n - 1
    else if (askIndex.value >= n) askIndex.value = Math.max(0, n - 1)
    if (n > prev) {
      void nextTick(() => {
        scrollBottom()
        askEl.value?.focus()
      })
    }
  },
)
watch(
  () => ask.value?.q.id ?? '',
  (id) => {
    askPick.value = -1
    askDraft.value = ''
    askMode.value = 'answer'
    void nextTick(() => {
      if (id) askEl.value?.focus()
      else composerEl.value?.focus()
    })
  },
)

function moveAsk(delta: number) {
  const n = pendingAsks.value.length
  if (!n) return
  askIndex.value = Math.min(Math.max(askIndex.value + delta, 0), n - 1)
}

const askAnswerReady = computed(() => {
  const t = ask.value
  if (!t) return false
  if (t.q.kind === 'plan') return true
  return askPick.value >= 0 || askDraft.value.trim() !== ''
})

function pickOption(i: number) {
  askPick.value = i
  askDraft.value = ''
}

function focusOther() {
  askPick.value = -1
  void nextTick(() => askTextEl.value?.focus())
}

function startPlanEdit() {
  askMode.value = 'edit'
  askDraft.value = ask.value?.q.text ?? ''
  void nextTick(() => askTextEl.value?.focus())
}

function startPlanRevise() {
  askMode.value = 'revise'
  askDraft.value = ''
  void nextTick(() => askTextEl.value?.focus())
}

async function submitAsk() {
  const target = ask.value
  if (!target || askBusy.value) return
  const q = target.q
  // 安装确认卡只有两个按钮，没有输入框可提交——按键路径也别把它当问题处理。
  if (q.kind === 'install') return
  askBusy.value = true
  try {
    if (q.kind === 'plan') {
      if (askMode.value === 'revise') {
        await answerQuestion(q, askDraft.value.trim(), 'revise')
      } else if (askMode.value === 'edit') {
        const edited = askDraft.value.trim()
        if (!edited) return
        await answerQuestion(q, edited === q.text.trim() ? '' : edited, 'approve')
      } else {
        await answerQuestion(q, '', 'approve')
      }
      return
    }
    const answer = askPick.value >= 0 ? q.options[askPick.value] ?? '' : askDraft.value.trim()
    if (!answer) return
    await answerQuestion(q, answer)
  } finally {
    askBusy.value = false
  }
}

// 安装确认的点击权与技能页同一把尺：租户 owner/admin（端点也再核一次，403 111203）。
const canApproveSkills = computed(() => {
  const role = tenantState.value.role
  return role === 'owner' || role === 'admin'
})

// Flow 写操作权（doc/85 §12.2）：tenant role 至少 member；viewer 不显示写按钮（端点也再核）。
const canWriteFlows = computed(() => {
  const role = tenantState.value.role
  return role === 'owner' || role === 'admin' || role === 'member'
})

const flowNotificationsOpen = ref(false)
const flowWaitingNotices = ref<FlowWaitingNoticeItem[]>([])
const flowFocus = ref({ flowId: '', nonce: 0 })

// 联网策略 chip（95-flow-net-hitl §5）：三档菜单，默认自主模式。
// 形态照人类喜欢的样子（2026-11-28 参考图）：chip 上方的小浮层，行 = 图标 + 标题 + 描述，
// 当前项右侧打勾——不是盖满输入框的接管层。
const NETWORK_MODES: { mode: NetworkMode; label: string; desc: string; icon: string }[] = [
  { mode: 'ask_each', label: '联网前确认', desc: '每个 agent 联网前都问我', icon: '✋' },
  { mode: 'autonomous', label: '自主模式', desc: '首次联网时询问', icon: '🛡️' },
  { mode: 'full', label: '完全访问', desc: '联网不再询问', icon: '⚡' },
]
const networkMenuOpen = ref(false)
// 外点收起用：菜单浮层挪回 .net-mode 里（锚在 chip 上方），一个 ref 圈住 chip+菜单。
const netModeEl = ref<HTMLElement | null>(null)
const networkModeLabel = computed(
  () => NETWORK_MODES.find((m) => m.mode === networkMode.value)?.label ?? '自主模式',
)
// chip 行首的图标跟着当前档走（参考图里 chip = 图标 + 名字 + 箭头）。
const networkModeIcon = computed(
  () => NETWORK_MODES.find((m) => m.mode === networkMode.value)?.icon ?? '🛡️',
)
function pickNetworkMode(mode: NetworkMode) {
  setNetworkMode(mode)
  networkMenuOpen.value = false
}

// 联网审批卡：SSE requested → 弹卡；resolved → 消卡；重连 GET 恢复 pending。
type NetApprovalCard = {
  approvalId: string
  sessionId: string
  flowId: string
  callId: string
  agentName: string
  policy: string
}
const netApprovals = ref<NetApprovalCard[]>([])
const netApprovalBusy = ref('')
const netApprovalError = ref('')

function upsertNetApproval(card: NetApprovalCard) {
  if (netApprovals.value.some((c) => c.approvalId === card.approvalId)) return
  netApprovals.value = [...netApprovals.value, card]
}

function dropNetApproval(approvalId: string) {
  netApprovals.value = netApprovals.value.filter((c) => c.approvalId !== approvalId)
}

async function refreshNetApprovals(sessionId: string) {
  if (!sessionId) return
  try {
    const page = await listFlowNetApprovals(sessionId)
    const pending = page.approvals
      .filter((a: FlowNetApprovalItem) => a.status === 'pending')
      .map((a) => ({
        approvalId: a.approvalId,
        sessionId: a.sessionId,
        flowId: a.flowId,
        callId: a.callId,
        agentName: a.agentName,
        policy: a.policy,
      }))
    // 只保留本会话的 pending，其它会话的卡留给各自打开时恢复。
    netApprovals.value = [
      ...netApprovals.value.filter((c) => c.sessionId !== sessionId),
      ...pending,
    ]
  } catch {
    /* 重连恢复失败不挡对话；下次 SSE / 手动刷新再试 */
  }
}

async function decideNetApproval(approvalId: string, decision: 'allow' | 'deny') {
  if (netApprovalBusy.value) return
  netApprovalBusy.value = approvalId
  netApprovalError.value = ''
  try {
    await decideFlowNetApproval(approvalId, decision)
    dropNetApproval(approvalId)
  } catch (e) {
    // 行没了（404 120301：Flow 收场被收口器清行／跨租户同形）或已决定过（409 120303：
    // 迟到的重复点击）→ 卡没有理由再挂着，掉卡；决定生效前挂起的请求一直等人（doc/95 §4.5
    // 修订「一个提示一直等」），不存在「超时已删」这条 404 来路了。
    if (e instanceof ApiError && (e.code === CODE_FLOW_NET_APPROVAL_MISSING || e.code === CODE_FLOW_NET_APPROVAL_DECIDED)) {
      dropNetApproval(approvalId)
    } else {
      netApprovalError.value = e instanceof ApiError ? e.message : '联网审批失败'
    }
  } finally {
    netApprovalBusy.value = ''
  }
}

function openFlowDetail(flowId: string) {
  page.value = 'chat'
  flowNotificationsOpen.value = false
  flowFocus.value = { flowId, nonce: flowFocus.value.nonce + 1 }
}

// 通知「查看 Flow」（含成功通知）：先解析来源会话，再切过去钉详情——列表按当前
// sessionId 过滤，只钉详情不切会话会让「← 返回」落到空列表。与「去来源会话」同切会话，
// 但**不**代发恢复种子：gotoFlowRecovery 的种子只服务 waiting_user 接手轮。
async function openFlowInSourceSession(flowId: string, sourceSessionId?: string) {
  if (!sourceSessionId) {
    // 没解析到来源会话（详情拉取失败）：退回只钉详情，看完再点。
    openFlowDetail(flowId)
    return
  }
  await openSessionFromProjects(sourceSessionId, flowId)
}

// 统一入口（doc/92 §6.2）：FlowView 两处「去会话处理」与通知的「去来源会话」都走这里——
// 跳来源会话，目标会话空闲时代发一条指针种子（只有 flowId 与流程提醒，不含方向指令）；
// 主 Agent 恢复轮自己读现场、解释、再用问卡问方向。人始终在回路上，程序不替用户选分支。
async function gotoFlowRecovery(flowId: string, sourceSessionId?: string) {
  if (!sourceSessionId) {
    // 没带来源会话（详情未载全）：只钉开详情，看完再点。
    openFlowDetail(flowId)
    return
  }
  await openSessionFromProjects(sourceSessionId, flowId)
  await nextTick()
  // viewer 无写权限：只跳转不发种子（发了也 403，白烧一轮）。
  if (!canWriteFlows.value) return
  // 幂等只做前端状态检查：恢复轮中 Flow 仍 waiting_user，重复点击会起第二轮重复解释。
  const hasPendingQuestion = bubbles.value.some((b) => (b.questions ?? []).some((q) => q.status === 'pending'))
  if (busy.value || hasLiveBubble.value || hasPendingQuestion) return
  draft.value = `接手处理 Flow ${flowId}：它已停在 waiting_user。请先 read_flow 读现场，再向我解释问题，并用 ask_user 问下一步（给选项，我也可以自己写）。`
  onSend()
}

function openFlowTask(taskId: string) {
  flowNotificationsOpen.value = false
  taskFocus.value = {
    workspaceId: '',
    taskId,
    orchestrationId: '',
    questionId: '',
    notificationId: '',
    nonce: taskFocus.value.nonce + 1,
  }
  goPage('tasks')
}

async function prepareIndependentFlow(goal: string, sourceSessionId: string) {
  await openSessionFromProjects(sourceSessionId)
  draft.value = `/flow ${goal}`
  focusComposer()
}

// 「此来源在本会话中未出现」是前端对**用户气泡文本**的核对：提议只存在模型侧的 args 里，
// 没有服务端字段记录「用户原话里提过它」——用户说过 owner/repo 或链接就算出现过。
// 没提过的来源正是提示注入最可能的样子（从 PDF/网页里读来一条安装串），所以卡片要顶一行提醒。
function sourceSeenInSession(source?: SkillPreviewSource): boolean {
  if (!source) return false
  const needles = [
    source.owner && source.repo ? `${source.owner}/${source.repo}` : '',
    source.namespace && source.repo ? `${source.namespace}/${source.repo}` : '',
    source.url,
  ]
    .filter((s) => s && !s.startsWith('multipart:'))
    .map((s) => s.toLowerCase())
  if (!needles.length) return false
  return bubbles.value.some(
    (b) => b.role === 'user' && needles.some((n) => b.text.toLowerCase().includes(n)),
  )
}

// 安装卡的两个按钮：同一个 answer 端点，decision=approve/cancel。
// 结果由端点在 CAS 后写回 answer 列/card（res.answer），不需要再拉一次列表。
async function answerInstall(decision: 'approve' | 'cancel') {
  const target = ask.value
  if (!target || askBusy.value || !canApproveSkills.value) return
  askBusy.value = true
  try {
    await answerQuestion(target.q, '', decision)
  } finally {
    askBusy.value = false
  }
}

// 数字键选选项、Enter 提交（不抢输入框的按键——输入框自己的 keydown 负责）。
function onAskKeydown(ev: KeyboardEvent) {
  const target = ask.value
  if (!target || ev.isComposing || ev.keyCode === 229) return
  const el = ev.target as HTMLElement | null
  if (el?.tagName === 'INPUT' || el?.tagName === 'TEXTAREA') return
  if (ev.key === 'Enter' && askAnswerReady.value) {
    ev.preventDefault()
    void submitAsk()
    return
  }
  if (target.q.kind !== 'question') return
  if (!/^[1-9]$/.test(ev.key)) return
  const i = Number(ev.key) - 1
  if (i < target.q.options.length) {
    ev.preventDefault()
    pickOption(i)
  }
}

// 面板输入框的 Enter 提交（中文输入法选词的 Enter 只是上屏）。
function onAskTextKeydown(ev: KeyboardEvent) {
  if (ev.key !== 'Enter' || ev.shiftKey || ev.isComposing || ev.keyCode === 229) return
  ev.preventDefault()
  void submitAsk()
}

// —— 工具卡（doc/59）——
// 每次工具调用一张卡：默认一行摘要，展开看完整参数与回执原文。
// 技能三件说中文标签（doc/52 C5 的措辞保留），其余显示工具名 + 关键参数。
const SKILL_TOOL_NAMES = new Set(['read_skill', 'use_skill', 'read_skill_file'])
const TOOL_ARGS_CLIP = 2000
const TOOL_OUTPUT_CLIP = 8000

function toolArgsOf(t: ToolCard): Record<string, unknown> {
  try {
    const parsed = JSON.parse(t.args) as unknown
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

function argText(a: Record<string, unknown>, key: string): string {
  const v = a[key]
  return typeof v === 'string' ? v : ''
}

function oneLine(s: string, n = 90): string {
  const flat = s.replace(/\s+/g, ' ').trim()
  return flat.length > n ? `${flat.slice(0, n)}…` : flat
}

function clipped(s: string, limit: number): string {
  if (s.length <= limit) return s
  return `${s.slice(0, limit)}\n…（后面还有 ${(s.length - limit).toLocaleString()} 字符，已截断）`
}

function toolCardLabel(t: ToolCard): string {
  const a = toolArgsOf(t)
  const skill = argText(a, 'name') || '（未知技能）'
  if (t.name === 'use_skill') return `使用技能：${skill}`
  if (t.name === 'read_skill_file') return `查看技能文件：${skill}${argText(a, 'path') ? ` / ${argText(a, 'path')}` : ''}`
  if (t.name === 'read_skill') return `查看技能：${skill}`
  if (t.name === 'web_search') return `搜索：${oneLine(argText(a, 'query'))}`
  if (t.name === 'web_fetch') return `抓取：${oneLine(argText(a, 'url'))}`
  if (t.name === 'read_file') {
    const offset = a.offset
    const from = typeof offset === 'number' && offset > 0 ? `（从第 ${offset} 行）` : ''
    return `读取：${oneLine(argText(a, 'path'))}${from}`
  }
  if (t.name === 'bash') return `执行：${oneLine(argText(a, 'command'))}`
  if (t.name === 'write_file' || t.name === 'edit_file') return `写文件：${oneLine(argText(a, 'path'))}`
  const rest = oneLine(t.args || '')
  return rest && rest !== '{}' ? `${t.name}：${rest}` : t.name
}

// 工具错误文本恒以「错误：」开头（tools.go 的 toolErrorText，doc/59）。
// 技能三件的失败还是 JSON 信封（116001/116107/…）：成功回执以 <skill 开头。
function toolCardFail(t: ToolCard): string {
  if (!t.output) return ''
  if (t.output.startsWith('错误：')) return t.output
  if (!SKILL_TOOL_NAMES.has(t.name) || t.output.startsWith('<skill')) return ''
  try {
    const parsed = JSON.parse(t.output) as { code?: unknown; message?: unknown }
    if (typeof parsed.code === 'number' && parsed.code !== 0) {
      return typeof parsed.message === 'string' && parsed.message
        ? parsed.message
        : `技能工具失败（${parsed.code}）`
    }
    return ''
  } catch {
    // 不是信封也不是 <skill：多半是工具层错误文本，按失败展示原文。
    return t.output
  }
}

function toolCardState(t: ToolCard, bubbleState: string): 'running' | 'failed' | 'done' {
  if (toolCardFail(t)) return 'failed'
  if (t.output === undefined) {
    return bubbleState === 'streaming' || bubbleState === 'offline' ? 'running' : 'done'
  }
  return 'done'
}

// 秒数文案（A1）：状态行与工具 chip 同一套计法。不足 1 分钟只报秒，免得「0m03s」这种。
function fmtElapsed(startedAt: number | undefined): string {
  if (!startedAt) return ''
  const total = Math.max(0, Math.floor((statusNow.value - startedAt) / 1000))
  return total < 60 ? `${total}s` : `${Math.floor(total / 60)}m${String(total % 60).padStart(2, '0')}s`
}

// 气泡级状态行（A1）：正文还没出、也没有在跑的工具时，说明这一拍在等什么。
// 有工具在跑就不在这里重复——秒数挂在那一行 chip 上，一眼看清慢在哪一步；
// 正文开始出了就靠光标，不再占一行字。
function bubbleStatus(b: Bubble): string {
  if (b.state !== 'streaming' || b.text) return ''
  if (b.tools?.some((t) => toolCardState(t, b.state) === 'running')) return ''
  const elapsed = fmtElapsed(b.startedAt)
  const suffix = elapsed ? ` · ${elapsed}` : ''
  return b.tools?.length ? `正在继续${suffix}` : `正在思考${suffix}`
}

// 工具 chip 文案：执行中带秒数（A1）——工具是长停顿最常见的那一段。
function toolChip(t: ToolCard, bubbleState: string): string {
  const state = toolCardState(t, bubbleState)
  if (state === 'failed') return '失败'
  if (state !== 'running') return ''
  const elapsed = fmtElapsed(t.startedAt)
  return elapsed ? `执行中 · ${elapsed}` : '执行中'
}

// 气泡里两块内容（正文 / 工具卡）谁在上。历史上卡片一直挂在正文下方，但这个 run 的行序
// 是 tool_call → tool_result → assistant：卡片才是先发生的那件事，画到下面就是在倒着讲。
// chat.ts 的 toolsFirst 记下这个先后（历史面按 offset 判、实时面按第一帧判）。
function bubbleBlocks(b: Bubble): Array<'text' | 'tools'> {
  const hasText = !!b.text
  const hasTools = b.role === 'assistant' && !!b.tools?.length
  if (!hasTools) return hasText ? ['text'] : []
  if (!hasText) return ['tools']
  return b.toolsFirst ? ['tools', 'text'] : ['text', 'tools']
}

// 思考区块的展开态写回（19v6-01 §2）：:open 受 b.reasoningOpen 控制，@toggle 把用户点击的结果
// 同步回字段——否则 Vue 重渲染的 open 与用户点击互相打架。**默认收起**（字段缺省 = 收起）；
// 流式期间每来一帧只追加文本、不重置展开态，所以这里写回的手动展开/收起会保持到收口。
function onReasoningToggle(b: Bubble, e: Event) {
  b.reasoningOpen = (e.target as HTMLDetailsElement).open
}

function askStatusLabel(q: AskQuestion): string {
  if (q.status === 'stale') return '已失效'
  if (q.status === 'pending') {
    if (q.kind === 'plan') return '待批准'
    if (q.kind === 'install') return '待确认'
    return '待回答'
  }
  if (q.kind === 'plan') return q.decision === 'revise' ? '已驳回' : '已批准'
  // 安装行的结果文本由程序写（可能成功也可能过期/失败），标签只能说「已处理」；
  // 取消是例外——decision 就是人的那个动作。
  if (q.kind === 'install') return q.decision === 'cancel' ? '已取消' : '已处理'
  return '已回答'
}

// 看板是 run 的实时进度（doc/41 §5.2），按 kimi 的 TodoPanel 挂在输入区上方：
// 取对话里最后一条看板帧；完成数/总数与折叠都在前端算。
// 右侧 Todo 标签读的是 run_tasks（doc/78），boardText 只当重拉信号。
const latestBoardText = computed(() => {
  for (let i = bubbles.value.length - 1; i >= 0; i--) {
    const text = bubbles.value[i].board
    if (text) return text
  }
  return ''
})
// 当前会话最后一条带 runId 的助手气泡：Todo 标签按它去读本场看板。
const latestRunId = computed<RunID | null>(() => {
  for (let i = bubbles.value.length - 1; i >= 0; i--) {
    const b = bubbles.value[i]
    if (b.role === 'assistant' && b.runId) return b.runId
  }
  return null
})
const board = computed(() => {
  const text = latestBoardText.value
  return text ? boardRows(text) : []
})
const todoRows = computed(() => board.value.filter((r) => r.status !== 'deleted'))
const todoDone = computed(() => todoRows.value.filter((r) => r.status === 'completed').length)
const todoOpen = ref(true)
const todoExpanded = ref(false)
const TODO_VISIBLE = 5
const todoShown = computed(() =>
  todoExpanded.value ? todoRows.value : todoRows.value.slice(0, TODO_VISIBLE),
)
const todoHidden = computed(() => todoRows.value.length - todoShown.value.length)
const todoPercent = computed(() =>
  todoRows.value.length ? Math.round((todoDone.value / todoRows.value.length) * 100) : 0,
)

function todoIcon(status: string): string {
  if (status === 'completed') return '✓'
  if (status === 'in_progress') return '●'
  return '○'
}

function todoLabel(status: string): string {
  if (status === 'completed') return '已完成'
  if (status === 'in_progress') return '进行中'
  if (status === 'pending') return '待办'
  return status
}

// 变更同步（doc/46 Loop A）：别的窗口删了会话/项目——本地当场失效（气泡作废 / 落点清回默认），
// 失效永远跟重拉，事件本身不携带状态。
onMutation((evt) => {
  if (evt.type === 'session_deleted') {
    // 侧栏只在切会话/收尾时重拉，剪掉这一条否则死链一直躺着（点进去是空对话 + 404）。
    onSessionDeleted(evt.id)
  } else if (evt.type === 'workspace_deleted') {
    onWorkspaceDeleted({ id: evt.id })
    // 侧栏自己存着项目行与项目名，不清不拉就会一直躺着一个死项目（doc/50 A5）。
    void loadSidebarTree()
  } else if (evt.type === 'workspace_renamed') {
    void loadSidebarTree()
  } else if (evt.type === 'session_icon_changed' || evt.type === 'workspace_icon_changed') {
    // 图标是展示字段且事件不带值（doc/50）：重拉树对齐；当事 tab 已在成功回调里本地改过，
    // 这里再多拉一次是幂等的兜底（SSE 对所有 tab 一视同仁）。
    void loadSidebarTree()
  } else if (evt.type === 'agent_tasks_changed' || evt.type === 'agent_orchestrations_changed') {
    // 全局左侧入口也消费任务事件（doc/72 §7.3）：只重拉聚合，不在事件里带状态。
    scheduleAttention()
  } else if (evt.type === 'flow_net_approval_requested') {
    try {
      const payload = evt.data ? JSON.parse(evt.data) as NetApprovalCard : null
      if (payload?.approvalId && payload.sessionId) upsertNetApproval(payload)
    } catch {
      /* 坏载荷忽略 */
    }
  } else if (evt.type === 'flow_net_approval_resolved') {
    dropNetApproval(evt.id)
  }
})

// 服务端变更事件流（doc/46 B3）：登录后挂 EventSource，租户切换换一条流，退出关掉。
// 与 BroadcastChannel 并存——后者是同机快路径，前者是跨机跨端的正路，两源同一份失效逻辑。
watch(authState, (on) => {
  if (on) ensureEventStream()
  else closeEventStream()
}, { immediate: true })
watch(
  () => tenantState.value.id,
  () => {
    if (!authState.value) return
    closeEventStream()
    ensureEventStream()
  },
)

const listEl = ref<HTMLElement | null>(null)
const composerEl = ref<HTMLTextAreaElement | null>(null)
const pinned = ref(true)
const fileEl = ref<HTMLInputElement | null>(null)
const askNew = ref(false)
const copiedKey = ref('')
const lightbox = ref('')
const lightboxZoom = ref(false)
// 换图/关灯箱都要回到适应窗口，否则上一张的放大态会带过来。
watch(lightbox, () => {
  lightboxZoom.value = false
})
const showPassword = ref(false)

const loggedIn = computed(() => authState.value)
const tenant = computed(() => tenantState.value)
const initial = computed(() => (tenant.value.name || '我').slice(0, 1))
const account = ref('')
const password = ref('')
const authBusy = ref(false)
const authError = ref('')

const starters = [
  '这个工作区里现在有哪些文件？',
  '用三句话说说你能帮我做什么',
  '把我下一条消息整理成待办清单',
]

function roleLabel(role: string): string {
  if (role === 'owner') return '所有者'
  if (role === 'admin') return '管理员'
  if (role === 'member') return '成员'
  if (role === 'viewer') return '查看者'
  return role
}

function kindLabel(kind: string): string {
  // 「个人」→「我的」：租户是**用户自己的那一个**（注册时自动建），说「个人」像在说类别。
  if (kind === 'personal') return '我的'
  if (kind === 'team') return '团队'
  return kind
}

type TenantItem = { id: string; name: string; kind: string; role: string; status: string }

const switcherEl = ref<HTMLElement | null>(null)
const menuOpen = ref(false)
// 窄屏抽屉（doc/51 §5）：桌面端 .rail-body 是常驻的 display:contents，
// ≤860px 时同一份 DOM 变成抽屉，导航、树、账户的状态都不复制。
const isMobile = ref(false)
const drawerOpen = ref(false)
const drawerEl = ref<HTMLElement | null>(null)
const menuBtnEl = ref<HTMLButtonElement | null>(null)
let mobileMq: MediaQueryList | null = null
let liveProbe: number | undefined
const tenants = ref<TenantItem[]>([])
const switching = ref(false)
const switchError = ref('')
const createOpen = ref(false)
const createName = ref('')
const createError = ref('')
const createBusy = ref(false)

async function loadTenants() {
  const res = await authFetch('/api/tenants')
  const body = (await res.json().catch(() => null)) as {
    code?: number
    message?: string
    data?: { tenants?: TenantItem[] }
  } | null
  if (!res.ok || !body || body.code !== 0) {
    switchError.value = body?.message || '工作区列表加载失败'
    return
  }
  tenants.value = body.data?.tenants ?? []
}

// 侧栏（doc/48 A2 → doc/50）：数据是「项目 → 对话」两层。
//
// 数据 = GET /api/workspaces + GET /api/sessions（**不带 workspaceId**，服务端返回本人全部
// 会话，每行自带 workspaceId）——按 workspaceId 挂到项目下，零后端改动。
//
// 两条实测约束（doc/50 §2）：① 默认项目不保证排第一（服务端按 created_at 升序，本账号
// 「验收项目」比「默认」早 107 ms）→ 客户端把 isDefault 排前；② 存量会话的 workspaceId
// 可能是 null → 只在存在时多出一组「未归项目」。
// 排序（doc/50 §2，2026-11-30 改）：isDefault 第一，其后按 updatedAt（最近动过）降序——
// 刚建的项目、刚改名/换图标的自动浮到最前；老项目 updatedAt 相同（迁移回填 = createdAt）
// 再按 createdAt 降序兜底。服务端序保持 created_at 升序不变（doc/35 A2）。
type SidebarGroup = { workspace: Workspace; sessions: SessionListItem[] }

// A3 起模板渲染这棵树。loose（未归项目）不是真的 Workspace，用 key 区分，模板只认
// name / isDefault / icon / sessions。icon 是右键「更换图标」挑的 emoji（doc/50）；
// loose 组没有真项目行，icon 恒空。
type TreeGroup = { key: string; name: string; isDefault: boolean; icon: string; sessions: SessionListItem[] }

const sidebarGroups = ref<SidebarGroup[]>([])
const looseSessions = ref<SessionListItem[]>([])
const recentLoading = ref(false)
const recentError = ref('')

// 只记**被收起**的项目：首屏默认全展开，不需要初始化。
const collapsed = ref<Set<string>>(new Set())

const treeGroups = computed<TreeGroup[]>(() => {
  const groups: TreeGroup[] = sidebarGroups.value.map((g) => ({
    key: g.workspace.id,
    name: g.workspace.name,
    isDefault: !!g.workspace.isDefault,
    icon: g.workspace.icon,
    sessions: g.sessions,
  }))
  if (looseSessions.value.length) {
    groups.push({ key: 'loose', name: '未归项目', isDefault: false, icon: '', sessions: looseSessions.value })
  }
  return groups
})

function toggleProject(key: string) {
  const next = new Set(collapsed.value)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  collapsed.value = next
}

const byCreatedDesc = (a: SessionListItem, b: SessionListItem) =>
  a.createdAt < b.createdAt ? 1 : a.createdAt > b.createdAt ? -1 : 0

// 整栏 10 条上限（doc/50 §3）：所有会话先排成一条全局时间倒序列表，取前 N 条，
// 分组只渲染这 N 条里属于它的——「展示更多」+10，「收起」回到 10。
const visibleCount = ref(10)
const allSessionsDesc = computed(() => treeGroups.value.flatMap((g) => g.sessions).sort(byCreatedDesc))
const visibleIds = computed(
  () => new Set(allSessionsDesc.value.slice(0, visibleCount.value).map((s) => s.id)),
)
const truncated = computed(() => allSessionsDesc.value.length > visibleCount.value)

// 项目内再限 10 条（用户 2026-10-24 定）：项目自己的「展示全部」只放开它自己，
// 别的项目仍受整栏上限——「收起」把各自放开的部分也一并收回。
const PER_PROJECT_LIMIT = 10
const expandedProjects = ref<Set<string>>(new Set())

// 被截光的分组不应渲染出一条空 <ul>（那会凭空多一段竖线）。
function visibleSessions(g: TreeGroup): SessionListItem[] {
  if (expandedProjects.value.has(g.key)) return g.sessions
  return g.sessions.filter((s) => visibleIds.value.has(s.id)).slice(0, PER_PROJECT_LIMIT)
}

function projectHasMore(g: TreeGroup): boolean {
  return !expandedProjects.value.has(g.key) && g.sessions.length > visibleSessions(g).length
}

function toggleProjectAll(g: TreeGroup) {
  const next = new Set(expandedProjects.value)
  if (next.has(g.key)) next.delete(g.key)
  else next.add(g.key)
  expandedProjects.value = next
}

function collapseAll() {
  visibleCount.value = 10
  expandedProjects.value = new Set()
}

// 已删会话的墓碑：删除广播摘掉的是**当前**树里的那一行，但此刻可能有一次树重拉在飞
// （它的响应是删除之前取的），落地时会把整棵树覆盖回去——刚删掉的会话又冒回侧栏，
// 点进去是死链（404）。墓碑在每次建树时把这些 id 滤掉，堵住这条竞态。
// 会话 id 是 ULID、不会被复用，所以滤掉不会误伤别的东西。
const deletedSessionIds = new Set<string>()

function removeSessionFromTree(id: string) {
  deletedSessionIds.add(id)
  for (const g of sidebarGroups.value) g.sessions = g.sessions.filter((s) => s.id !== id)
  looseSessions.value = looseSessions.value.filter((s) => s.id !== id)
}

// ── 侧栏右键菜单（doc/50）：项目行与对话行共用 TreeContextMenu，一个弹层两态 ──
//
// 菜单只管「对哪一行动作」，动作本身走既有端点：改图标 PATCH /icon、删除 DELETE（带
// ConfirmDialog 确认，文案对齐项目页）。成功后本地先改（icon）/本地摘除（删除），再
// broadcastMutation 让别的 tab 跟上；服务端也会发 SSE 事件，收到时重拉树兜底对齐。
type TreeMenuTarget =
  | { kind: 'workspace'; workspace: Workspace }
  | { kind: 'session'; session: SessionListItem }

const treeMenu = ref<{ x: number; y: number; target: TreeMenuTarget } | null>(null)
const treeMenuBusy = ref(false)
const treeMenuError = ref('')
const dialogueDiagnosticAvailable = ref(false)
watch(loggedIn, async (logged) => {
  if (!logged) return
  try {
    await getDialogueRetrievalStatus()
    dialogueDiagnosticAvailable.value = true
  } catch {
    dialogueDiagnosticAvailable.value = false
  }
}, { immediate: true })

// loose（未归项目）不是真项目行，右键不弹菜单；会话行不受此限。
function workspaceByKey(key: string): Workspace | undefined {
  return sidebarGroups.value.find((g) => g.workspace.id === key)?.workspace
}

function openTreeProjectMenu(e: MouseEvent, g: TreeGroup) {
  const ws = workspaceByKey(g.key)
  if (!ws) return
  treeMenuError.value = ''
  treeMenu.value = { x: e.clientX, y: e.clientY, target: { kind: 'workspace', workspace: ws } }
}

function openTreeSessionMenu(e: MouseEvent, s: SessionListItem) {
  treeMenuError.value = ''
  treeMenu.value = { x: e.clientX, y: e.clientY, target: { kind: 'session', session: s } }
}

function closeTreeMenu() {
  treeMenu.value = null
  treeMenuError.value = ''
}

// 菜单标题行右侧的当前图标与「能不能删」：默认项目可装饰不可删（服务端 114005）。
const treeMenuCurrentIcon = computed(() => {
  const t = treeMenu.value?.target
  if (!t) return ''
  return t.kind === 'session' ? t.session.icon : t.workspace.icon
})
const treeMenuCanDelete = computed(() => {
  const t = treeMenu.value?.target
  if (!t) return false
  return t.kind === 'session' || !t.workspace.isDefault
})

const treeMenuCanDiagnose = computed(() => {
  const t = treeMenu.value?.target
  return !!t && t.kind === 'workspace' && t.workspace.owner && dialogueDiagnosticAvailable.value
})

function onTreeMenuDiagnose() {
  const t = treeMenu.value?.target
  if (!t || t.kind !== 'workspace') return
  if (directDiagnostic) {
    // 已经在诊断页：就地换项目，不再开新标签页。
    setDiagnosticWorkspace(t.workspace.id)
  } else {
    // 同源新标签页需要 opener 才能继承 sessionStorage 中的登录态。
    window.open(`/diagnostics?workspaceId=${encodeURIComponent(t.workspace.id)}`, '_blank')
  }
  closeTreeMenu()
}

// 诊断页里项目行点击 = 就地切换诊断项目并展开它的会话组；点的是当前项目则照旧展开/收起。
// 聊天页行为不变（仍是 toggleProject）。loose（未归项目）不是真项目行，不切换（同 openTreeProjectMenu 规矩）。
function onTreeProjectClick(g: TreeGroup) {
  if (directDiagnostic && g.key !== 'loose' && workspaceByKey(g.key)) {
    if (g.key !== diagnosticWorkspaceId.value) {
      setDiagnosticWorkspace(g.key)
      const next = new Set(collapsed.value)
      next.delete(g.key)
      collapsed.value = next
      return
    }
  }
  toggleProject(g.key)
}

// icon 的键在组件上要随目标换而重挂（内部「菜单 ↔ 网格」态才复位）。
const treeMenuKey = computed(() => {
  const t = treeMenu.value?.target
  if (!t) return ''
  return t.kind === 'session' ? `s:${t.session.id}` : `w:${t.workspace.id}`
})

function applySessionIcon(id: string, icon: string) {
  for (const g of sidebarGroups.value) {
    const s = g.sessions.find((x) => x.id === id)
    if (s) s.icon = icon
  }
  const loose = looseSessions.value.find((x) => x.id === id)
  if (loose) loose.icon = icon
}

function applyWorkspaceIcon(id: string, icon: string) {
  const g = sidebarGroups.value.find((x) => x.workspace.id === id)
  if (g) g.workspace.icon = icon
}

async function onTreeMenuIcon(icon: string) {
  const t = treeMenu.value?.target
  if (!t || treeMenuBusy.value) return
  treeMenuBusy.value = true
  treeMenuError.value = ''
  try {
    if (t.kind === 'session') {
      await patchSessionIcon(t.session.id, icon)
      applySessionIcon(t.session.id, icon)
      broadcastMutation({ type: 'session_icon_changed', id: t.session.id })
    } else {
      await patchWorkspaceIcon(t.workspace.id, icon)
      applyWorkspaceIcon(t.workspace.id, icon)
      broadcastMutation({ type: 'workspace_icon_changed', id: t.workspace.id })
    }
    closeTreeMenu()
  } catch (e) {
    treeMenuError.value = e instanceof ApiError ? e.message : '改图标失败'
  } finally {
    treeMenuBusy.value = false
  }
}

// ── 侧栏删除：菜单「删除」项 → ConfirmDialog → 既有 DELETE 端点 ──
//
// 语义与项目页同一套：会话软删可找回、有活 run 服务端 409（文案留在弹窗里）；
// 项目删除级联名单用侧栏树现成的会话清单（另一个 tab 刚建的可能不在名单里——
// 服务端按真实行级联，名单只用于确认文案与本地收口）。
type TreeDeleteTarget =
  | { kind: 'workspace'; workspace: Workspace; sessionIds: string[] }
  | { kind: 'session'; session: SessionListItem }

const treeDelete = ref<TreeDeleteTarget | null>(null)
const treeDeleteBusy = ref(false)
const treeDeleteError = ref('')

function askTreeDelete() {
  const t = treeMenu.value?.target
  if (!t) return
  if (t.kind === 'workspace') {
    const group = treeGroups.value.find((g) => g.key === t.workspace.id)
    treeDelete.value = {
      kind: 'workspace',
      workspace: t.workspace,
      sessionIds: (group?.sessions ?? []).map((s) => s.id),
    }
  } else {
    treeDelete.value = { kind: 'session', session: t.session }
  }
  closeTreeMenu()
}

const treeDeleteTitle = computed(() =>
  treeDelete.value?.kind === 'workspace' ? '删除项目？' : '删除这场对话？',
)

const treeDeleteBody = computed(() => {
  const t = treeDelete.value
  if (!t) return ''
  if (t.kind === 'workspace') {
    const n = t.sessionIds.length
    const sessions = n
      ? `项目里的 ${n} 场对话会一起删除（之后一段时间内还能找回，但会被自动清理）。`
      : '项目里还没有对话。'
    return `“${t.workspace.name}”会被删除。${sessions}项目目录里的文件会清掉。`
  }
  return `“${t.session.title || '未命名对话'}”的会话档案会被删除（之后一段时间内还能找回，但会被自动清理）；项目目录里的产出文件不受影响。`
})

async function confirmTreeDelete() {
  const t = treeDelete.value
  if (!t || treeDeleteBusy.value) return
  treeDeleteBusy.value = true
  treeDeleteError.value = ''
  try {
    if (t.kind === 'workspace') {
      await deleteWorkspace(t.workspace.id)
      treeDelete.value = null
      broadcastMutation({ type: 'workspace_deleted', id: t.workspace.id })
      // 连带收口（丢实例 / 落点退回默认）+ 重拉树：级联名单以服务端真实行为准。
      onWorkspaceDeleted({ id: t.workspace.id, sessionIds: t.sessionIds })
      void loadSidebarTree()
    } else {
      await deleteSession(t.session.id)
      treeDelete.value = null
      broadcastMutation({ type: 'session_deleted', id: t.session.id })
      onSessionDeleted(t.session.id)
    }
  } catch (e) {
    // 409 114007（正在运行）等文案原样留在弹窗里，窗不关。
    treeDeleteError.value = e instanceof ApiError ? e.message : '删除失败'
  } finally {
    treeDeleteBusy.value = false
  }
}

function cancelTreeDelete() {
  if (treeDeleteBusy.value) return
  treeDelete.value = null
  treeDeleteError.value = ''
}

// ── 侧栏「新建项目」：入口是头部 ＋，弹 CreateProjectDialog；接口与项目页同一个
// POST /api/workspaces（api.ts 的 createWorkspace，import 里别名 createWorkspaceApi——
// 本文件另有一个同名函数管「创建租户」）。成功后重拉侧栏树让新项目落进来；
// 创建不广播变更事件（doc/46 把 created 类留作后话），本 tab 靠重拉对齐；
// 项目页开着时再 bump projectsReloadNonce，避免只侧栏有、项目页没有。
const projCreateOpen = ref(false)
const projCreateBusy = ref(false)
const projCreateError = ref('')
const projectsReloadNonce = ref(0)

function openProjectCreate() {
  projCreateOpen.value = true
  projCreateError.value = ''
}

function closeProjectCreate() {
  if (projCreateBusy.value) return
  projCreateOpen.value = false
  projCreateError.value = ''
}

async function confirmProjectCreate(name: string) {
  if (projCreateBusy.value || !name.trim()) return
  projCreateBusy.value = true
  projCreateError.value = ''
  try {
    await createWorkspaceApi(name.trim())
    projCreateOpen.value = false
    await loadSidebarTree()
    projectsReloadNonce.value++
  } catch (e) {
    projCreateError.value = e instanceof ApiError ? e.message : '创建失败'
  } finally {
    projCreateBusy.value = false
  }
}

function onWorkspaceCreated() {
  void loadSidebarTree()
}

async function loadSidebarTree() {
  if (!loggedIn.value) {
    sidebarGroups.value = []
    looseSessions.value = []
    return
  }
  recentLoading.value = true
  recentError.value = ''
  try {
    // 一起等：一条成功一条失败时宁可不显示，也不显示半棵树。
    const [wsRes, sessRes] = await Promise.all([listWorkspaces(), listSessions()])
    const byWorkspace = new Map<string, SessionListItem[]>()
    const loose: SessionListItem[] = []
    for (const s of [...sessRes.sessions].sort(byCreatedDesc)) {
      // 墓碑：删除之后才落地的列表（在飞的重拉、删除后紧接着的一次重拉）仍可能带着
      // 那一行。滤掉它——已删的会话不该再回到侧栏。
      if (deletedSessionIds.has(s.id)) continue
      if (!s.workspaceId) {
        loose.push(s)
        continue
      }
      const bucket = byWorkspace.get(s.workspaceId)
      if (bucket) bucket.push(s)
      else byWorkspace.set(s.workspaceId, [s])
    }
    const workspaces = sortWorkspacesForDisplay(wsRes.workspaces)
    sidebarGroups.value = workspaces.map((workspace) => ({
      workspace,
      sessions: byWorkspace.get(workspace.id) ?? [],
    }))
    looseSessions.value = loose
  } catch (e) {
    recentError.value = e instanceof ApiError ? e.message : '会话列表加载失败'
  } finally {
    recentLoading.value = false
  }
}

async function openRecentSession(id: string) {
  if (directDiagnostic) {
    location.assign(`/?sessionId=${encodeURIComponent(id)}`)
    return
  }
  // 打开任意会话就收起抽屉（doc/51 §5）：焦点不回菜单按钮——用户已经选了下一步。
  void closeDrawer(false)
  if (id === sessionId.value) return
  page.value = 'chat'
  await openChat(id)
}

function syncMobile() {
  isMobile.value = mobileMq?.matches ?? false
  if (!isMobile.value) drawerOpen.value = false
}

async function openDrawer() {
  if (!isMobile.value || drawerOpen.value) return
  menuOpen.value = false
  drawerOpen.value = true
  await nextTick()
  drawerEl.value?.querySelector<HTMLElement>('.nav button')?.focus()
}

async function closeDrawer(returnFocus = true) {
  if (!drawerOpen.value) return
  drawerOpen.value = false
  if (!returnFocus) return
  await nextTick()
  menuBtnEl.value?.focus()
}

function goPage(next: Page) {
  if (directDiagnostic) {
    // 诊断页的导航回主壳：记住想去的页，整页跳回去（诊断页不挂聊天机制）。
    sessionStorage.setItem('tako.page', next)
    location.assign('/')
    return
  }
  page.value = next
  flowNotificationsOpen.value = false
  void closeDrawer(false)
}

// 技能详情里「上传工具」跳到工具区时预填命令名（doc/52 F3）。
const toolsPrefill = ref('')
function openToolsFor(name: string) {
  toolsPrefill.value = name
  goPage('tools')
}

async function toggleMenu() {
  menuOpen.value = !menuOpen.value
  if (!menuOpen.value) {
    createOpen.value = false
    return
  }
  switchError.value = ''
  createError.value = ''
  await loadTenants()
}

async function pickTenant(row: TenantItem) {
  if (switching.value) return
  if (row.id === tenant.value.id) {
    menuOpen.value = false
    return
  }
  switching.value = true
  switchError.value = ''
  try {
    const res = await switchTenant(row.id)
    if (!res.ok) {
      if (res.status !== 401) switchError.value = res.message
      return
    }
    menuOpen.value = false
    createOpen.value = false
  } finally {
    switching.value = false
  }
}

function openCreate() {
  createOpen.value = true
  createName.value = ''
  createError.value = ''
}

async function createWorkspace() {
  if (createBusy.value) return
  createBusy.value = true
  createError.value = ''
  try {
    const res = await authFetch('/api/tenants', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ name: createName.value }),
    })
    const body = (await res.json().catch(() => null)) as {
      code?: number
      message?: string
      data?: { tenant?: { id?: string } }
    } | null
    if (!res.ok || !body || body.code !== 0 || !body.data?.tenant?.id) {
      createError.value = body?.message || '创建失败'
      return
    }
    const switched = await switchTenant(body.data.tenant.id)
    if (!switched.ok) {
      createError.value = switched.message
      await loadTenants()
      return
    }
    menuOpen.value = false
    createOpen.value = false
  } finally {
    createBusy.value = false
  }
}

function onDocPointer(ev: PointerEvent) {
  if (menuOpen.value) {
    const root = switcherEl.value
    if (root && ev.target instanceof Node && !root.contains(ev.target)) {
      menuOpen.value = false
      createOpen.value = false
    }
  }
  // 联网模式菜单（95-flow-net-hitl §5）：点 chip 与浮层之外的任何地方都收起——
  // 与 switcher 同一套纪律。chip 自己的 @click 负责开/关，这里只管「点别处」。
  // 浮层在 .net-mode 里（锚 chip 上方），一个 contains 就圈住两者。
  if (networkMenuOpen.value) {
    const t = ev.target instanceof Node ? ev.target : null
    if (!netModeEl.value?.contains(t)) networkMenuOpen.value = false
  }
}

async function doLogin() {
  authError.value = ''
  authBusy.value = true
  try {
    const res = await loginWithPassword(account.value, password.value)
    if (!res.ok) {
      // 状态码是给网关分类的，用户只需要知道哪不对（409：… 这种前缀只会让人去搜错误码）。
      authError.value = res.message
      return
    }
    password.value = ''
  } finally {
    authBusy.value = false
  }
}

function logout() {
  // 先销服务端会话行（cookie 不销行的话，boot 探测会把会话「复活」），再清本地显示态。
  void authLogout()
  // 处理项与跨页跳转都按账号算：换账号后旧 id 在新账号下必然 404，先清空。
  attentionItems.value = []
  attentionError.value = ''
  taskFocus.value = { workspaceId: '', taskId: '', orchestrationId: '', questionId: '', notificationId: '', nonce: 0 }
}

// undefined = 没有待切换的项目（普通「新对话」，沿用当前落点）；null = 明确回默认项目。
const pendingWorkspace = ref<string | null | undefined>(undefined)

// 多会话后「新开一段」不再丢掉有 sid 的对话——它留在侧栏后台继续跑。
// 只有「还没发出去的一段」（无 sid 且有草稿/附件）真的会丢：这种实例不在侧栏里，没处点回来。
function hasUnsentDraft(): boolean {
  return !sessionId.value && (draft.value.trim() !== '' || attachments.value.length > 0)
}

function focusComposer() {
  void nextTick(() => {
    fitComposer()
    composerEl.value?.focus()
  })
}

function requestNewSession() {
  pendingWorkspace.value = undefined
  if (!hasUnsentDraft()) {
    startNewChat()
    return
  }
  askNew.value = true
}

function confirmNewSession() {
  askNew.value = false
  const landing = pendingWorkspace.value
  pendingWorkspace.value = undefined
  startNewChat(landing)
}

function cancelNewSession() {
  askNew.value = false
  pendingWorkspace.value = undefined
}

// 项目页「开新对话」：先切落点，再判断当前对话要不要确认丢弃。
function startChatInProject(workspaceId: string | null) {
  if (directDiagnostic) {
    sessionStorage.setItem('tako.page', 'chat')
    location.assign('/')
    return
  }
  if (!hasUnsentDraft()) {
    startNewChat(workspaceId)
    return
  }
  pendingWorkspace.value = workspaceId
  askNew.value = true
}

// 空对话的落点选择器（A3b）：列表直接复用侧栏的项目数据，不新增接口。
// 默认项目可能从未写进 localStorage（null），渲染时把它显示成默认项目本身。
const landingOptions = computed(() => sidebarGroups.value.map((g) => g.workspace))
const landingValue = computed(
  () =>
    activeWorkspaceId.value ??
    landingOptions.value.find((w) => w.isDefault)?.id ??
    landingOptions.value[0]?.id ??
    '',
)
function onPickLanding(ev: Event) {
  const id = (ev.target as HTMLSelectElement).value
  setActiveWorkspace(id || null)
}

// —— 左侧「任务」展开与「需要我处理」（doc/72 §7/§8.2）——
// 数据是当前项目的聚合读面，全部现算；本页不存第二份计数，事件到了就重拉。
const tasksExpanded = ref(sessionStorage.getItem('tako.tasksExpanded') === '1')
watch(tasksExpanded, (v) => sessionStorage.setItem('tako.tasksExpanded', v ? '1' : '0'))

const attentionItems = ref<AttentionItem[]>([])
const attentionLoading = ref(false)
const attentionError = ref('')
const attentionWorkspaceId = computed(() => {
  const active = activeWorkspaceId.value
  if (active && sidebarGroups.value.some((g) => g.workspace.id === active)) return active
  return landingOptions.value.find((w) => w.isDefault)?.id ?? landingOptions.value[0]?.id ?? ''
})

const ATTENTION_LABEL: Record<string, string> = {
  question: '待回答',
  plan_review: '计划待决策',
  interrupted: '已中断，待恢复',
  delivery_failed: '交付失败',
  publication_blocked: '发布受阻',
}
function attentionLabel(item: AttentionItem): string {
  if (item.kind === 'question' && item.count > 1) return `待回答（${item.count}）`
  return ATTENTION_LABEL[item.kind] ?? item.kind
}

// —— 对话页右侧任务面板（doc/77）——
// 作用域跟当前项目（与左侧处理项同一份解析），不跟会话；偏好只存展开状态。
const taskDockOpen = ref(localStorage.getItem('tako.chatTaskDock') !== '0')
watch(taskDockOpen, (v) => localStorage.setItem('tako.chatTaskDock', v ? '1' : '0'))

// —— 左侧导航栏收起（与 ChatDock/FlowDock 窄轨同一形态）——
// 收起后只剩图标条：导航/新对话/头像点击先展开再执行；会话树收起时隐藏。
const railOpen = ref(localStorage.getItem('tako.rail') !== '0')
watch(railOpen, (v) => localStorage.setItem('tako.rail', v ? '1' : '0'))
function railGo(next: Page) {
  railOpen.value = true
  goPage(next)
}
function railNewSession() {
  if (directDiagnostic) {
    sessionStorage.setItem('tako.page', 'chat')
    location.assign('/')
    return
  }
  railOpen.value = true
  requestNewSession()
}
function railMenu() {
  if (!railOpen.value) { railOpen.value = true; return }
  toggleMenu()
}
// 面板自己的一份定位参数：对话页是 v-show 常驻，与任务页共用 nonce 会让隐藏面板弹重复抽屉。
const dockReloadNonce = ref(0)
const dockFocus = ref({
  workspaceId: '',
  taskId: '',
  orchestrationId: '',
  questionId: '',
  notificationId: '',
  nonce: 0,
})
function openAttentionInline(item: AttentionItem) {
  if (item.kind === 'interrupted' && item.notificationId) {
    void openSessionForAttention(item)
    return
  }
  dockFocus.value = {
    workspaceId: attentionWorkspaceId.value,
    taskId:
      item.kind === 'question' || item.kind === 'interrupted' || item.kind === 'publication_blocked'
        ? item.taskId
        : '',
    orchestrationId:
      item.kind === 'plan_review' || item.kind === 'delivery_failed' ? item.orchestrationId : '',
    questionId: item.kind === 'question' ? item.questionId : '',
    notificationId: item.kind === 'delivery_failed' ? item.notificationId : '',
    nonce: dockFocus.value.nonce + 1,
  }
}

// 回复结尾的改动清单点进来：展开工作区并请求打开那个文件（nonce 让同一路径再点也生效）。
// 工作区自己决定「新建标签还是只切换」。
const dockFileRequest = ref({ path: '', nonce: 0 })
function openDockFile(path: string) {
  if (!path) return
  taskDockOpen.value = true
  dockFileRequest.value = { path, nonce: dockFileRequest.value.nonce + 1 }
}

let attentionTimer: ReturnType<typeof setTimeout> | null = null
function scheduleAttention() {
  if (attentionTimer) clearTimeout(attentionTimer)
  attentionTimer = setTimeout(() => {
    attentionTimer = null
    void loadAttention()
  }, 120)
}

async function loadAttention() {
  if (!loggedIn.value) {
    attentionItems.value = []
    return
  }
  const wid = attentionWorkspaceId.value
  if (!wid) {
    attentionItems.value = []
    return
  }
  attentionLoading.value = true
  attentionError.value = ''
  try {
    attentionItems.value = (await getTaskAttention(wid)).items
  } catch (e) {
    attentionItems.value = []
    attentionError.value = e instanceof ApiError ? e.message : '处理项没拉到'
  } finally {
    attentionLoading.value = false
  }
}

watch(attentionWorkspaceId, () => void loadAttention())
// 事件流重连、窗口重新聚焦都从 PG 重建一次（重连间隙的事件可能没赶上本页）。
onEventStreamOpen(() => {
  scheduleAttention()
  dockReloadNonce.value++
  if (sessionId.value) void refreshNetApprovals(sessionId.value)
})
function onWindowFocus() {
  if (!loggedIn.value) return
  scheduleAttention()
  if (taskDockOpen.value) dockReloadNonce.value++
  // 联网审批卡与 PG 对齐：审批等人无上限，错过 SSE resolved(flow_ended)（收口器发的）
  // 的窗口回来时，靠 GET 重建 pending、掉掉已收场的卡——与 SSE 重连同一条恢复路径。
  if (sessionId.value) void refreshNetApprovals(sessionId.value)
}

// 定位：用显式 id 传给任务页，不引入路由依赖。nonce 让「同一个处理项再点一次」也生效。
const taskFocus = ref({
  workspaceId: '',
  taskId: '',
  orchestrationId: '',
  questionId: '',
  // doc/73 §7.2：交付失败处理项带着可恢复的通知 id，任务页据此打开恢复面板。
  notificationId: '',
  nonce: 0,
})
function openAttention(item: AttentionItem) {
  const wid = attentionWorkspaceId.value
  // 协调 run 中断（带通知）不是 Task 中断：进来源会话，由用户显式点「继续」复用既有续跑。
  if (item.kind === 'interrupted' && item.notificationId) {
    void openSessionForAttention(item)
    return
  }
  taskFocus.value = {
    workspaceId: wid,
    // 发布受阻进最终 Task 的发布面板（doc/74 §11.3），不是组视图也不是通知恢复。
    taskId:
      item.kind === 'question' || item.kind === 'interrupted' || item.kind === 'publication_blocked'
        ? item.taskId
        : '',
    orchestrationId:
      item.kind === 'plan_review' || item.kind === 'delivery_failed' ? item.orchestrationId : '',
    questionId: item.kind === 'question' ? item.questionId : '',
    notificationId: item.kind === 'delivery_failed' ? item.notificationId : '',
    nonce: taskFocus.value.nonce + 1,
  }
  goPage('tasks')
}

// 通知 → 编排组 → 来源会话：两步现读服务端，不在左侧存会话 id。
async function openSessionForAttention(item: AttentionItem) {
  try {
    const n = await getNotification(item.notificationId)
    const o = await getOrchestration(n.orchestrationId)
    if (o.orchestration.sourceSessionId) await openSessionFromProjects(o.orchestration.sourceSessionId)
  } catch (e) {
    taskFocus.value = {
      workspaceId: attentionWorkspaceId.value,
      taskId: '',
      orchestrationId: item.orchestrationId,
      questionId: '',
      notificationId: item.notificationId,
      nonce: taskFocus.value.nonce + 1,
    }
    goPage('tasks')
    void e
  }
}

// 侧栏「运行中」：本 tab 里正在跑的实例（本地 busy），收口后自动消失，不重拉列表。
const runningIds = computed(
  () => new Set(chatList.filter((c) => c.busy.value && c.sessionId.value).map((c) => c.sessionId.value as string)),
)

async function openSessionFromProjects(id: string, flowId?: string) {
  page.value = 'chat'
  flowNotificationsOpen.value = false
  if (flowId) {
    // 先钉 flowFocus，再切会话：避免 FlowDock 的 session 监听把「随后才打开」的详情清掉。
    openFlowDetail(flowId)
  } else {
    // 面板「去会话处理」：清掉定位，防止切会话时又被 focus 钉回详情。
    flowFocus.value = { flowId: '', nonce: flowFocus.value.nonce + 1 }
  }
  await openChat(id)
  if (flowId) openFlowDetail(flowId)
  else focusComposer()
}

// 删除一场会话：后台实例直接丢；正在看的那场保留实例、清成空白并显示死因横幅（落点不变）。
function discardChat(id: string) {
  const inst = chatList.find((c) => c.sessionId.value === id)
  if (!inst) return
  if (inst === activeChat.value) {
    inst.closeOnDeleted(id)
    return
  }
  dropChat(inst)
}

function onSessionDeleted(id: string) {
  removeSessionFromTree(id)
  discardChat(id)
}

// 删项目连带的会话：名单里的实例全丢；所有把它当落点的实例退回默认项目。
// 跨窗口事件只带项目 id，没有 sessionIds——用「落点 = 该项目」认出本 tab 里属于它的会话。
function onWorkspaceDeleted(payload: { id: string; sessionIds?: string[] }) {
  const ids = new Set(payload.sessionIds ?? [])
  for (const c of chatList) if (c.activeWorkspaceId.value === payload.id && c.sessionId.value) ids.add(c.sessionId.value)
  for (const sid of ids) discardChat(sid)
  for (const c of [...chatList]) if (c.activeWorkspaceId.value === payload.id) c.setActiveWorkspace(null)
}

function applyStarter(text: string) {
  draft.value = text
  void nextTick(() => composerEl.value?.focus())
}

function onSend() {
  send()
  void nextTick(() => {
    fitComposer()
    composerEl.value?.focus()
  })
}

// 叫停这一轮（doc/48 A3）：引擎的 POST /api/runs/:id/stop 早就有（server.go:75），
// 前端一次没调过——方向错了只能刷新页面，那场 run 还在服务端跑着、token 还在烧。
const stopping = ref(false)
const stopError = ref('')

// target 给等人面板用：面板顶掉输入框时气泡可能是 offline（拉不到帧），按 streaming 找会找不到。
// 没有气泡可点（run 是别的 tab/端发起的）时退回实例记下的 liveRunId——停止是会话级能力，
// 不是「只有发起这一轮的那个 tab 才能停」。
async function stopCurrent(target?: Bubble) {
  if (stopping.value) return
  const runId =
    target?.runId ??
    bubbles.value.find((x) => x.state === 'streaming' && x.runId)?.runId ??
    activeChat.value.liveRunId.value
  if (!runId) return
  stopping.value = true
  stopError.value = ''
  try {
    await stopRun(runId as RunID)
    // 服务端幂等（停了再调仍回 stopped）。这里先本地落定，界面立刻有反应；
    // 流随后收到 terminal 帧会再收口一次（两边一致，不会打架）。
    if (activeChat.value.liveRunId.value === runId) activeChat.value.liveRunId.value = null
    if (target) target.state = 'stopped'
    else {
      const own = bubbles.value.find((x) => x.runId === runId && (x.state === 'streaming' || x.state === 'offline'))
      if (own) own.state = 'stopped'
    }
  } catch (e) {
    stopError.value = e instanceof ApiError ? e.message : '叫停失败'
  } finally {
    stopping.value = false
  }
}

// 斜杠菜单（doc/85 §12.2；施工包 M1）：输入框以「/」开头且还没打空格时，
// 在输入框上方列出执行方式。它只负责选模式——正文里 /flow 的字样由 chat.ts 的 send() 剥掉。
// 触发规则与 send() 的解析规则一致：只认最前面一个指令，正文中间的 /flow 不弹菜单也不切模式。
// 只列 /flow：agent 是默认方式（不打斜杠就是它），列出来是多余选项。
type ExecMode = 'flow'
const EXEC_MODES: { mode: ExecMode; label: string; desc: string }[] = [
  { mode: 'flow', label: '/flow · Dynamic Workflow', desc: '模型写一段受限脚本，用循环、分支与动态扇出决定派哪些子代理' },
]
const slashOpen = ref(false)
const slashIndex = ref(0)

// 已经打了一半的指令（「/」之后、第一个空格之前）；不满足触发条件时为 null。
const slashQuery = computed<string | null>(() => {
  const t = draft.value
  if (!t.startsWith('/') || /\s/.test(t)) return null
  return t.slice(1)
})
const slashMatches = computed(() => {
  const q = slashQuery.value
  if (q === null) return []
  const lower = q.toLowerCase()
  return EXEC_MODES.filter((m) => m.mode.startsWith(lower))
})
// 没有匹配项时不留空浮层（施工包 §12.2）：菜单收起，正文按普通消息处理。
const slashVisible = computed(() => slashOpen.value && slashMatches.value.length > 0)

watch(draft, () => {
  if (!slashMatches.value.length) {
    slashOpen.value = false
    return
  }
  slashOpen.value = true
  slashIndex.value = 0
})

// 选中执行方式：按 A 方案把「/xxx 」写回输入框，发送时由 send() 剥掉指令本体。
function applySlashCommand(mode: ExecMode) {
  draft.value = `/${mode} `
  slashOpen.value = false
  void nextTick(() => {
    fitComposer()
    composerEl.value?.focus()
  })
}

// 中文输入法选词时 Enter 只是上屏，不能当成发送。
function onDraftKeydown(ev: KeyboardEvent) {
  // 菜单开着时先归它处理：↑↓ 移动、Enter 选中、Esc 关闭，都不落给「发送」。
  if (slashVisible.value) {
    const n = slashMatches.value.length
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      ev.preventDefault()
      slashIndex.value = (slashIndex.value + (ev.key === 'ArrowDown' ? 1 : n - 1)) % n
      return
    }
    if (ev.key === 'Escape') {
      ev.preventDefault()
      slashOpen.value = false
      return
    }
    if (ev.key === 'Enter' && !ev.shiftKey && !ev.isComposing && ev.keyCode !== 229) {
      ev.preventDefault()
      const picked = slashMatches.value[slashIndex.value]
      if (picked) applySlashCommand(picked.mode)
      return
    }
  }
  if (ev.key !== 'Enter' || ev.shiftKey || ev.isComposing || ev.keyCode === 229) return
  ev.preventDefault()
  onSend()
}

function fitComposer() {
  const el = composerEl.value
  if (!el) return
  el.style.height = 'auto'
  // 用户拖过高度（composerMin > 0）就让自动增高长到用户定的那档，没拖过仍是原来的 168px。
  const cap = Math.max(168, composerMin.value)
  el.style.height = `${Math.min(el.scrollHeight, cap)}px`
}

// 输入框高度拖动（composer-resize）：用户拖出来的最小高度，本机偏好，0 = 跟随内容自动增高。
// 存 localStorage 不入库：它只影响这台设备的排版，不改变任何会话/帧数据。
const COMPOSER_MIN_KEY = 'tako.composer.minHeight'
const composerMaxHeight = () => Math.min(480, Math.round(window.innerHeight * 0.55))
const composerMin = ref(Math.min(Number(localStorage.getItem(COMPOSER_MIN_KEY)) || 0, composerMaxHeight()))
let gripDrag: { y: number; start: number } | null = null

function onGripDown(ev: PointerEvent) {
  ev.preventDefault()
  const el = ev.currentTarget as HTMLElement
  el.setPointerCapture(ev.pointerId)
  // 起点取当前实际高度而不是 composerMin：自动高度时后者是 0，拖 120px 只会长到 120（少了基线那截）。
  const h = composerEl.value?.getBoundingClientRect().height
  gripDrag = { y: ev.clientY, start: h ? Math.round(h) : composerMin.value }
}

function onGripMove(ev: PointerEvent) {
  if (!gripDrag) return
  const next = Math.min(composerMaxHeight(), Math.max(0, gripDrag.start + (gripDrag.y - ev.clientY)))
  // 低于 48px 没有意义（比默认行高还矮），直接归 0 = 自动高度。
  composerMin.value = next < 48 ? 0 : next
  fitComposer()
}

function onGripUp(ev: PointerEvent) {
  if (!gripDrag) return
  gripDrag = null
  const el = ev.currentTarget as HTMLElement
  if (el.hasPointerCapture(ev.pointerId)) el.releasePointerCapture(ev.pointerId)
  if (composerMin.value) localStorage.setItem(COMPOSER_MIN_KEY, String(composerMin.value))
  else localStorage.removeItem(COMPOSER_MIN_KEY)
  composerEl.value?.focus()
}

function resetComposerHeight() {
  composerMin.value = 0
  localStorage.removeItem(COMPOSER_MIN_KEY)
  void nextTick(fitComposer)
}

watch(draft, () => {
  void nextTick(fitComposer)
})

// 剪贴板在非安全上下文 / 权限被拒时会失败。以前静默吞掉，用户以为复制成功、粘出来是空的。
const copyFailedKey = ref('')

async function copyBubble(key: string, text: string) {
  try {
    await navigator.clipboard.writeText(text)
    copiedKey.value = key
    copyFailedKey.value = ''
    window.setTimeout(() => {
      if (copiedKey.value === key) copiedKey.value = ''
    }, 1400)
  } catch {
    copiedKey.value = ''
    copyFailedKey.value = key
    window.setTimeout(() => {
      if (copyFailedKey.value === key) copyFailedKey.value = ''
    }, 1400)
  }
}

function onWindowKey(ev: KeyboardEvent) {
  if (ev.key !== 'Escape') return
  if (lightbox.value) {
    lightbox.value = ''
    return
  }
  if (drawerOpen.value) {
    void closeDrawer()
    return
  }
  if (menuOpen.value) {
    menuOpen.value = false
    createOpen.value = false
    return
  }
  cancelNewSession()
}

const MAX_ATTACH = 4
const MAX_FILE_BYTES = 5 * 1024 * 1024

const HEIC_RE = /\.(heic|heif)$/i
const EXT_MIME: Record<string, string> = {
  png: 'image/png', jpg: 'image/jpeg', jpeg: 'image/jpeg', gif: 'image/gif',
  webp: 'image/webp', bmp: 'image/bmp', svg: 'image/svg+xml',
  pdf: 'application/pdf', mp3: 'audio/mpeg', wav: 'audio/wav', mp4: 'video/mp4',
  heic: 'image/heic', heif: 'image/heif',
}
const SERVER_MIME = new Set([
  'image/png', 'image/jpeg', 'image/gif', 'image/webp', 'image/bmp', 'image/svg+xml',
  'application/pdf', 'audio/mpeg', 'audio/wav', 'video/mp4',
])

function fileMime(f: File): string {
  if (f.type) return f.type.toLowerCase()
  const ext = f.name.split('.').pop()?.toLowerCase() ?? ''
  return EXT_MIME[ext] ?? ''
}

async function toJpeg(f: File): Promise<File> {
  const { default: heic2any } = await import('heic2any')
  const out = await heic2any({ blob: f, toType: 'image/jpeg', quality: 0.92 })
  const blob = Array.isArray(out) ? out[0] : out
  return new File([blob], f.name.replace(HEIC_RE, '.jpg'), { type: 'image/jpeg' })
}

function readBase64(f: File): Promise<string> {
  return new Promise<string>((resolve, reject) => {
    const r = new FileReader()
    r.onload = () => resolve(String(r.result).split(',')[1] ?? '')
    r.onerror = () => reject(r.error)
    r.readAsDataURL(f)
  })
}

const attachNotice = ref('')

async function addFiles(files: File[]) {
  const problems: string[] = []
  for (const raw of files) {
    if (attachments.value.length >= MAX_ATTACH) {
      problems.push(`最多 ${MAX_ATTACH} 个附件`)
      break
    }
    let f = raw
    let mime = fileMime(raw)
    if (mime === 'image/heic' || mime === 'image/heif' || HEIC_RE.test(raw.name)) {
      try {
        f = await toJpeg(raw)
        mime = 'image/jpeg'
      } catch {
        problems.push(`${raw.name}：HEIC 解不开，请先在照片里导出为 JPEG`)
        continue
      }
    }
    if (!SERVER_MIME.has(mime)) {
      problems.push(`${raw.name}：不支持 ${mime || '未知类型'}`)
      continue
    }
    if (f.size > MAX_FILE_BYTES) {
      problems.push(`${raw.name}：${fmtSize(f.size)} 超过 5MB`)
      continue
    }
    attachments.value.push({ name: f.name, img: { mime, dataBase64: await readBase64(f), name: f.name } })
  }
  attachNotice.value = problems.join('；')
}

function attachmentPreview(mime: string, dataBase64: string): string {
  if (!mime.startsWith('image/')) return ''
  return `data:${mime};base64,${dataBase64}`
}

watch(attachments, () => {
  if (!attachments.value.length) attachNotice.value = ''
}, { deep: true })

async function onPickFiles(ev: Event) {
  const input = ev.target as HTMLInputElement
  const files = Array.from(input.files ?? [])
  input.value = ''
  await addFiles(files)
}

function onPaste(ev: ClipboardEvent) {
  const files = Array.from(ev.clipboardData?.files ?? [])
  if (!files.length) return
  ev.preventDefault()
  void addFiles(files)
}

const dragActive = ref(false)
let dragDepth = 0

function canDrop(): boolean {
  return page.value === 'chat' && loggedIn.value
}

function hasFiles(e: DragEvent): boolean {
  return canDrop() && Array.from(e.dataTransfer?.types ?? []).includes('Files')
}

function onDragEnter(e: DragEvent) {
  if (!hasFiles(e)) return
  e.preventDefault()
  dragDepth++
  dragActive.value = true
}

function onDragOver(e: DragEvent) {
  if (!hasFiles(e)) return
  e.preventDefault()
  if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy'
}

function onDragLeave() {
  dragDepth = Math.max(0, dragDepth - 1)
  if (!dragDepth) dragActive.value = false
}

async function onDrop(e: DragEvent) {
  e.preventDefault()
  dragDepth = 0
  dragActive.value = false
  const files = Array.from(e.dataTransfer?.files ?? [])
  if (files.length) await addFiles(files)
}

function removeAttachment(i: number) {
  attachments.value.splice(i, 1)
}

function isImage(m: MediaRef): boolean {
  return m.mime.startsWith('image/')
}

function mediaLabel(m: MediaRef): string {
  if (m.name) return m.name
  if (m.seq != null) return `图片 ${m.seq}`
  return `${m.mime} ${fmtSize(m.size)}`
}

// boardRows 把看板紧凑视图解析成行（doc/41 §5.2）：
// 文本形状是引擎侧定的「看板：\n#序号 [状态] 主题」——解析失败就整段不渲染（不硬猜）。
type BoardRow = { no: string; status: string; subject: string }
function boardRows(board: string): BoardRow[] {
  const rows: BoardRow[] = []
  for (const line of board.split('\n')) {
    const m = /^#(\d+)\s+\[(\w+)\]\s*(.*)$/.exec(line.trim())
    if (m) rows.push({ no: m[1], status: m[2], subject: m[3] })
  }
  return rows
}

function fmtSize(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)}MB`
  if (n >= 1024) return `${Math.round(n / 1024)}KB`
  return `${n}B`
}

function fmtTok(n: number): string {
  if (n >= 1000) {
    const k = n / 1000
    return `${k >= 100 ? Math.round(k) : Number(k.toFixed(1))}k`
  }
  return String(n)
}
function usageText(u: Usage): string {
  const a = fmtTok(u.promptTokens)
  const line = `↑${a} ↓${fmtTok(u.completionTokens)}`
  if (!u.window) return line
  const pct = (u.promptTokens / u.window) * 100
  const p = pct > 0 && pct < 1 ? '<1' : String(Math.round(pct))
  return `${line} · ${a}/${fmtTok(u.window)} (${p}%)`
}
function usageClass(u: Usage): string {
  if (!u.window) return ''
  const pct = (u.promptTokens / u.window) * 100
  return pct > 90 ? 'hot' : pct > 70 ? 'warm' : ''
}

// 子代理档案条（doc/44 §2.4）：只列当前会话；complete 才给「继续」。
// 继续不是 HTTP 调用——把带 sa_id 的意图写进输入框，交给父 agent 调 resume_subagent。
const subagents = ref<SubagentItem[]>([])
const subagentsOpen = ref(false)
const subagentsLoading = ref(false)
const subagentsError = ref('')
let subagentsToken = 0

async function loadSubagents() {
  const sid = sessionId.value
  const token = ++subagentsToken
  if (!sid) {
    subagents.value = []
    subagentsLoading.value = false
    subagentsError.value = ''
    return
  }
  subagentsLoading.value = true
  subagentsError.value = ''
  try {
    const res = await getSessionSubagents(sid)
    if (token !== subagentsToken) return
    subagents.value = res.subagents
  } catch (e) {
    if (token !== subagentsToken) return
    subagentsError.value = e instanceof ApiError ? e.message : '子代理列表加载失败'
  } finally {
    if (token === subagentsToken) subagentsLoading.value = false
  }
}

function toggleSubagents() {
  subagentsOpen.value = !subagentsOpen.value
  if (subagentsOpen.value) void loadSubagents()
}

function subagentStatus(status: string): string {
  return status === 'complete' ? '已完成' : '未完成'
}

function fmtDateTime(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  return d.toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit' })
}

function continueSubagent(sa: SubagentItem) {
  const line = `请用 resume_subagent 继续子代理 ${sa.saId}（${sa.agentName}）：接着它刚才的任务继续做下去，完成后把结果告诉我。`
  // 同一个实例的指令已经在输入框里就不再追加（连点防护）。
  if (draft.value.includes(`resume_subagent 继续子代理 ${sa.saId}`)) {
    focusComposer()
    return
  }
  const current = draft.value.trimEnd()
  draft.value = current ? `${current}\n\n${line}` : line
  focusComposer()
}

// 会话切换：旧会话的档案不能留在新会话的条上；切到有 id 的会话才拉。
watch(sessionId, (id) => {
  if (directDiagnostic) return
  subagents.value = []
  subagentsOpen.value = false
  void loadSubagents()
  void loadSidebarTree()
  if (id) void refreshNetApprovals(id)
}, { immediate: true })

// 打开某条会话时展开它所属项目，并保证它没被上限截掉：否则人会「打开了一个在
// 侧栏里看不见的会话」。被截时只放开**这一个项目**，不动整栏上限。也监听
// treeGroups——首屏 sessionId 先到、树后到，只盯 sessionId 会错过这一次。
// expandedProjects 不是监听源，所以用户主动「收起」之后不会被这里立刻顶回去。
watch([sessionId, treeGroups], () => {
  if (directDiagnostic) return
  const id = sessionId.value
  if (!id) return
  const group = treeGroups.value.find((g) => g.sessions.some((s) => s.id === id))
  if (!group) return
  if (collapsed.value.has(group.key)) {
    const next = new Set(collapsed.value)
    next.delete(group.key)
    collapsed.value = next
  }
  if (!visibleSessions(group).some((s) => s.id === id)) {
    const next = new Set(expandedProjects.value)
    next.add(group.key)
    expandedProjects.value = next
  }
}, { immediate: true })

// 一轮 run 收口后刷新：子代理 wire 的 terminal 行是跑完才写的，忙时不重拉；
// 同拍 bump 右侧目录树——agent 刚写出的文件/文件夹还在组件缓存里，不重拉要手点刷新。
const treeRefreshNonce = ref(0)
watch(busy, (now, prev) => {
  if (!prev || now) return
  void loadSubagents()
  treeRefreshNonce.value++
})

function scrollBottom() {
  const el = listEl.value
  if (!el) return
  // **空列表时不要滚**：.list 里装的是「从一句话开始」的空态，滚到底会把开头
  // （小标题 + 大标题）推出视野——窄屏上尤其明显（对话区被顶栏挤矮了）。
  if (!bubbles.value.length) {
    el.scrollTop = 0
    return
  }
  el.scrollTop = el.scrollHeight
}

function jumpBottom() {
  pinned.value = true
  scrollBottom()
}

watch(bubbles, () => {
  if (pinned.value) nextTick(scrollBottom)
}, { deep: true })

const mediaSrc = ref<Record<string, string>>({})
const mediaPending = new Set<string>()

async function loadMedia(path: string) {
  if (mediaSrc.value[path] || mediaPending.has(path)) return
  mediaPending.add(path)
  try {
    const res = await authFetch(mediaUrl(path))
    if (!res.ok) return
    const url = URL.createObjectURL(await res.blob())
    if (mediaSrc.value[path]) {
      URL.revokeObjectURL(url)
      return
    }
    mediaSrc.value = { ...mediaSrc.value, [path]: url }
  } finally {
    mediaPending.delete(path)
  }
}

watch(
  bubbles,
  () => {
    for (const b of bubbles.value) for (const m of b.media ?? []) void loadMedia(m.path)
  },
  { deep: true, immediate: true },
)

watch(authState, async (ok) => {
  if (!ok) {
    resetAllChats()
    cancelNewSession()
    menuOpen.value = false
    return
  }
  // 登录后把页面滚回顶部：窄屏下登录页会把密码框滚进视野，登录后那个滚动位置
  // 会一直留着（body 的 overflow:hidden 挡不住程序化滚动）→ 用户看到半截界面。
  document.body.scrollTop = 0
  document.documentElement.scrollTop = 0
  window.scrollTo(0, 0)
  if (directDiagnostic) {
    await loadTenants()
    await loadSidebarTree()
    void loadAttention()
    return
  }
  await loadTenants()
  await loadSidebarTree()
  void loadAttention()
  await reconcile()
  const wantSession = new URLSearchParams(location.search).get('sessionId')
  if (wantSession) {
    history.replaceState(null, '', '/')
    await openChat(wantSession)
  }
  await nextTick()
  await fillOlderUntilScrollable()
  scrollBottom()
  composerEl.value?.focus()
})

// 成员页归档、离开也会 switchTenant，但够不着 useChat。
// 登录时 id 从空变成有值，那一轮由上面的 authState 负责，这里跳过，避免拉两次。
watch(
  () => tenant.value.id,
  async (id, prev) => {
    if (!loggedIn.value || !id || !prev || id === prev) return
    if (directDiagnostic) {
      await loadTenants()
      await loadSidebarTree()
      return
    }
    // 换租户：旧租户的所有实例（含后台观察者）立即作废，再按新租户的存储键重建一场。
    resetAllChats()
    await showTenantSession()
    await loadTenants()
    await nextTick()
    await fillOlderUntilScrollable()
    scrollBottom()
  },
)

onMounted(async () => {
  // boot 登录态探测（Cookie 会话）：结果落在 authState，登录后的装载走下面 authState 的
  // watch（false→true 那一拍）——这里不再按 sessionStorage 假定登录态。
  void bootAuth()
  mobileMq = window.matchMedia('(max-width: 860px)')
  syncMobile()
  mobileMq.addEventListener('change', syncMobile)
  window.addEventListener('keydown', onWindowKey)
  window.addEventListener('pointerdown', onDocPointer)
  window.addEventListener('focus', onWindowFocus)
  // 诊断页只装配侧栏需要的数据（租户/项目树/处理项），不挂聊天观察者与媒体机制。
  if (directDiagnostic) {
    if (loggedIn.value) {
      await loadTenants()
      void loadAttention()
      await loadSidebarTree()
    }
    return
  }
  // 「当前会话」可能跑着别的 tab/端发起的 run：空转时低频核对，发现就接管帧面并给出停止入口。
  // 只在页面可见时问；后台 tab 不烧请求。
  liveProbe = window.setInterval(() => {
    if (document.visibilityState === 'visible' && loggedIn.value) void activeChat.value.probeLive()
  }, 5000)
  if (!loggedIn.value) return
  await loadTenants()
  void loadAttention()
  await reconcile()
  const wantSession = new URLSearchParams(location.search).get('sessionId')
  if (wantSession) {
    history.replaceState(null, '', '/')
    await openChat(wantSession)
  }
  await nextTick()
  await fillOlderUntilScrollable()
  scrollBottom()
  composerEl.value?.focus()
})

onBeforeUnmount(() => {
  mobileMq?.removeEventListener('change', syncMobile)
  window.removeEventListener('keydown', onWindowKey)
  window.removeEventListener('pointerdown', onDocPointer)
  window.removeEventListener('focus', onWindowFocus)
  if (liveProbe !== undefined) window.clearInterval(liveProbe)
  if (statusClock !== undefined) window.clearInterval(statusClock)
  for (const url of Object.values(mediaSrc.value)) URL.revokeObjectURL(url)
})

async function onScroll() {
  const el = listEl.value
  if (!el) return
  pinned.value = el.scrollHeight - el.scrollTop - el.clientHeight < 40
  if (el.scrollTop < 40 && !atStart.value) {
    const before = el.scrollHeight
    await loadOlder()
    await nextTick()
    el.scrollTop += el.scrollHeight - before
  }
}

// 窗口只有最近五轮，内容不足一屏时 .list 滚不动，scroll 事件永远不会来——
// 「上滚」就无从发生。这里主动往更早补页，直到列表能滚或到会话开头。
// 上限 20 页：整页都是工具账本行的会话不至于空转。
async function fillOlderUntilScrollable() {
  for (let i = 0; i < 20; i++) {
    await nextTick()
    const el = listEl.value
    if (!el || atStart.value || el.scrollHeight > el.clientHeight) return
    const before = el.scrollHeight
    await loadOlder()
    await nextTick()
    if (!listEl.value || listEl.value.scrollHeight <= before) return
  }
}

// 提示条点击：先确保往前翻一页（能滚时用户也可能直接点它），再在仍不足一屏时继续补页。
// 保持原来的阅读位置：本来贴底就回到底，否则按新增高度把视口往下让。
async function loadOlderFromHint() {
  const el = listEl.value
  if (!el || loadingOlder.value) return
  const before = el.scrollHeight
  const wasPinned = pinned.value
  await loadOlder()
  await nextTick()
  if (wasPinned) scrollBottom()
  else if (listEl.value) listEl.value.scrollTop += listEl.value.scrollHeight - before
  await fillOlderUntilScrollable()
}
</script>

<template>
  <InviteLanding v-if="inviteToken" :token="inviteToken" @leave="leaveInvite" />
  <div
    v-else
    class="app"
    @dragenter="onDragEnter"
    @dragover="onDragOver"
    @dragleave="onDragLeave"
    @drop="onDrop"
  >
    <aside v-if="loggedIn" class="rail" :class="{ 'drawer-open': drawerOpen, collapsed: !railOpen }">
      <div class="brand">
        <span class="mark" aria-hidden="true">t</span>
        <div>
          <strong>tako</strong>
          <span class="brand-sub">工作区</span>
        </div>
        <FlowNotifications
          class="brand-flow"
          v-model:open="flowNotificationsOpen"
          :session-id="sessionId || ''"
          :workspace-id="activeWorkspaceId || ''"
          :can-write="canWriteFlows"
          @waiting-change="flowWaitingNotices = $event"
          @open-flow="openFlowDetail"
          @open-flow-session="openFlowInSourceSession"
          @goto-recovery="gotoFlowRecovery"
          @open-task="openFlowTask"
        />
        <button
          type="button"
          class="rail-fold"
          :aria-expanded="railOpen"
          :aria-label="railOpen ? '收起侧栏' : '展开侧栏'"
          @click="railOpen = !railOpen"
        >{{ railOpen ? '‹' : '›' }}</button>
      </div>

      <div class="new-wrap">
        <button type="button" class="new-chat" @click="railNewSession">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true">
            <path d="M8 3v10M3 8h10" />
          </svg>
          新对话
        </button>
        <div v-if="askNew" class="pop" role="dialog" aria-labelledby="new-chat-title">
          <p id="new-chat-title">这段还没发出去，新开后会丢。</p>
          <div class="pop-actions">
            <button type="button" class="pop-go" @click="confirmNewSession">仍然新开</button>
            <button type="button" class="pop-stay" @click="cancelNewSession">取消</button>
          </div>
        </div>
      </div>

      <button
        ref="menuBtnEl"
        type="button"
        class="menu-btn"
        aria-label="打开菜单"
        aria-controls="rail-drawer"
        :aria-expanded="drawerOpen"
        @click="openDrawer"
      >
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true">
          <path d="M2.5 4.5h11M2.5 8h11M2.5 11.5h11" />
        </svg>
      </button>

      <div v-if="drawerOpen" class="drawer-backdrop" aria-hidden="true" @click="closeDrawer()"></div>

      <div
        id="rail-drawer"
        ref="drawerEl"
        class="rail-body"
        :role="isMobile ? 'dialog' : undefined"
        :aria-modal="isMobile && drawerOpen ? 'true' : undefined"
        :aria-hidden="isMobile && !drawerOpen ? 'true' : undefined"
        :aria-label="isMobile ? '导航与项目' : undefined"
      >
      <nav class="nav" aria-label="页面">
        <button type="button" :class="{ on: page === 'chat' }" :aria-current="page === 'chat' ? 'page' : undefined" @click="railGo('chat')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M3 3.5h10v7.2H6.2L3 13z" stroke-linejoin="round" /></svg>
          对话
        </button>
        <button type="button" :class="{ on: page === 'projects' }" :aria-current="page === 'projects' ? 'page' : undefined" @click="railGo('projects')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M2.5 4.5h4l1.2 1.5h5.8v6.5h-11z" stroke-linejoin="round" /></svg>
          项目
        </button>
        <div class="nav-task">
          <button type="button" class="nav-task-main" :class="{ on: page === 'tasks' }" :aria-current="page === 'tasks' ? 'page' : undefined" @click="railGo('tasks')">
            <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M3.5 4.5h9M3.5 8h9M3.5 11.5h5.5" stroke-linecap="round" /></svg>
            任务
            <span v-if="attentionItems.length" class="nav-badge" data-testid="tasks-attention-count">{{ attentionItems.length }}</span>
          </button>
          <button
            type="button"
            class="nav-task-toggle"
            :aria-expanded="tasksExpanded"
            aria-label="展开需要我处理"
            data-testid="tasks-attention-toggle"
            @click="tasksExpanded = !tasksExpanded"
          >
            <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M4 6l4 4 4-4" stroke-linecap="round" stroke-linejoin="round" /></svg>
          </button>
        </div>
        <ul v-if="tasksExpanded" class="nav-attn" data-testid="tasks-attention">
          <li v-if="attentionLoading && !attentionItems.length" class="attn-note">正在加载…</li>
          <li v-else-if="attentionError" class="attn-note error" role="alert">{{ attentionError }}</li>
          <li v-else-if="!attentionItems.length" class="attn-note">没有需要你处理的事。</li>
          <li v-for="item in attentionItems" :key="`${item.kind}:${item.taskId || item.orchestrationId}:${item.notificationId}`">
            <button type="button" class="attn-item" @click="openAttention(item)">
              <span class="attn-title">{{ item.title }}</span>
              <span class="attn-kind">{{ attentionLabel(item) }}</span>
            </button>
          </li>
        </ul>
        <button type="button" :class="{ on: page === 'agents' }" :aria-current="page === 'agents' ? 'page' : undefined" @click="railGo('agents')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><circle cx="8" cy="5.2" r="2.2" /><path d="M3.4 13.2c.7-2.2 2.4-3.2 4.6-3.2s3.9 1 4.6 3.2" stroke-linecap="round" /></svg>
          助手
        </button>
        <button type="button" :class="{ on: page === 'skills' }" :aria-current="page === 'skills' ? 'page' : undefined" @click="railGo('skills')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M8 2.2l1.5 3.3 3.6.4-2.7 2.4.8 3.5L8 10l-3.2 1.8.8-3.5L2.9 5.9l3.6-.4z" stroke-linejoin="round" /></svg>
          技能
        </button>
        <button type="button" :class="{ on: page === 'tools' }" :aria-current="page === 'tools' ? 'page' : undefined" @click="railGo('tools')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><path d="M10.2 2.6a3.4 3.4 0 0 0-4.3 4.3L3 9.8l3.2 3.2 2.9-2.9a3.4 3.4 0 0 0 4.3-4.3l-2 2-1.6-.4-.4-1.6z" stroke-linejoin="round" /></svg>
          工具
        </button>
        <button type="button" :class="{ on: page === 'team' }" :aria-current="page === 'team' ? 'page' : undefined" @click="railGo('team')">
          <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true"><rect x="2.5" y="2.5" width="11" height="11" rx="2" /><path d="M5 8h6M8 5v6" stroke-linecap="round" /></svg>
          团队
        </button>
      </nav>

      <!-- 侧栏（doc/50）：项目 → 对话两层树。项目行整行点击收起/展开，默认全展开
           （collapsed 只记被收起的，所以首屏不用初始化）。 -->
      <section v-if="loggedIn" class="recent" aria-label="会话">
        <div class="recent-head">
          <span>项目</span>
          <span class="recent-actions">
            <button v-if="recentError" type="button" class="recent-retry" @click="loadSidebarTree">重试</button>
            <button
              type="button"
              class="recent-new"
              aria-label="新建项目"
              title="新建项目"
              data-testid="sidebar-project-new"
              @click="openProjectCreate"
            >＋</button>
          </span>
        </div>
        <p v-if="recentLoading && !treeGroups.length" class="recent-note">正在加载…</p>
        <p v-else-if="recentError" class="recent-note error" role="alert">{{ recentError }}</p>
        <p v-else-if="!treeGroups.length" class="recent-note">还没有项目。</p>
        <div v-else class="tree">
          <div v-for="g in treeGroups" :key="g.key" class="tree-group">
            <div class="tree-project-row">
            <button
              type="button"
              class="tree-project"
              :class="{ diagnosing: directDiagnostic && g.key === diagnosticWorkspaceId }"
              :data-testid="directDiagnostic && g.key === diagnosticWorkspaceId ? 'tree-project-diagnosing' : undefined"
              :aria-expanded="!collapsed.has(g.key)"
              @click="onTreeProjectClick(g)"
              @contextmenu.prevent="openTreeProjectMenu($event, g)"
            >
              <!-- 设了图标就用它当行首（用户挑的标记比通用文件夹更有辨识度）；没设沿用文件夹。 -->
              <span v-if="g.icon" class="tree-icon" aria-hidden="true">{{ g.icon }}</span>
              <svg v-else-if="!collapsed.has(g.key)" class="tree-folder" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M6 14l1.5-2.9A2 2 0 0 1 9.24 10H20a2 2 0 0 1 1.94 2.5l-1.54 6a2 2 0 0 1-1.95 1.5H4a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h3.9a2 2 0 0 1 1.69.9l.81 1.2a2 2 0 0 0 1.67.9H18a2 2 0 0 1 2 2v2" />
              </svg>
              <svg v-else class="tree-folder" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2Z" />
              </svg>
              <span class="tree-name">{{ g.name }}</span>
              <span v-if="g.isDefault" class="tree-badge">默认</span>
            </button>
            <button
              v-if="g.key !== 'loose'"
              type="button"
              class="tree-new"
              :aria-label="`在 ${g.name} 新建对话`"
              :title="`在「${g.name}」里开新对话`"
              @click="startChatInProject(g.key)"
            >＋</button>
            </div>
            <ul v-if="!collapsed.has(g.key) && visibleSessions(g).length" class="recent-list tree-sessions">
              <li v-for="s in visibleSessions(g)" :key="s.id">
                <button
                  type="button"
                  class="recent-item"
                  :class="{ on: s.id === sessionId }"
                  :title="s.title || '未命名对话'"
                  @click="openRecentSession(s.id)"
                  @contextmenu.prevent="openTreeSessionMenu($event, s)"
                >
                  <span v-if="s.icon" class="recent-icon" aria-hidden="true">{{ s.icon }}</span>
                  <span class="recent-title">{{ s.title || '未命名对话' }}</span>
                  <span v-if="runningIds.has(s.id)" class="recent-run" title="运行中">运行中</span>
                  <span class="recent-time">{{ fmtDateTime(s.createdAt) }}</span>
                </button>
              </li>
            </ul>
            <p v-if="!collapsed.has(g.key) && !g.sessions.length" class="recent-note tree-empty">还没有对话</p>
            <button
              v-if="!collapsed.has(g.key) && (expandedProjects.has(g.key) || projectHasMore(g))"
              type="button"
              class="tree-more"
              @click="toggleProjectAll(g)"
            >{{ expandedProjects.has(g.key) ? '收起' : '展示全部' }}</button>
          </div>
        </div>
        <!-- 就地展开比跳去项目页更近一步（doc/50 §3）：原来那条「在项目页看全部 →」不再需要，
             侧栏本身已是全量目录，项目页走导航的「项目」。 -->
        <button v-if="truncated" type="button" class="recent-more" @click="visibleCount += 10">展示更多</button>
        <button v-else-if="allSessionsDesc.length > 10" type="button" class="recent-more" @click="collapseAll">收起</button>
      </section>

      <div class="rail-foot">
        <span class="avatar" aria-hidden="true">{{ initial }}</span>
        <div ref="switcherEl" class="switcher">
          <button
            type="button"
            class="switcher-btn"
            :aria-expanded="menuOpen"
            aria-haspopup="menu"
            @click="railMenu"
          >
            <span class="who">
              <strong>{{ tenant.name || '当前工作区' }}</strong>
              <span>{{ roleLabel(tenant.role) || '已登录' }}</span>
            </span>
            <svg class="chevron" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true">
              <path d="M4 6.5 8 10.5 12 6.5" />
            </svg>
          </button>
          <div v-if="menuOpen" class="switcher-pop" role="menu">
            <div data-slot="pending-invites">
              <PendingInvites @changed="loadTenants" />
            </div>
            <template v-if="!createOpen">
              <button
                v-for="row in tenants"
                :key="row.id"
                type="button"
                role="menuitem"
                class="switcher-row"
                :class="{ on: row.id === tenant.id }"
                :disabled="switching"
                @click="pickTenant(row)"
              >
                <strong>{{ row.name }}</strong>
                <span class="tag">{{ kindLabel(row.kind) }}</span>
                <span class="tag">{{ roleLabel(row.role) }}</span>
              </button>
              <p v-if="switchError" class="auth-error" role="alert">{{ switchError }}</p>
              <!-- POST /api/tenants 建的是**团队**租户（CreateTeamTenant），说「创建工作区」
                   会让人以为能再建一个自己的——说清楚。 -->
              <button type="button" class="switch-create" @click="openCreate">+ 创建团队工作区</button>
            </template>
            <form v-else class="switch-create-form" @submit.prevent="createWorkspace">
              <label>
                团队工作区名称
                <input v-model="createName" type="text" autocomplete="off" />
              </label>
              <p v-if="createError" class="auth-error" role="alert">{{ createError }}</p>
              <div class="pop-actions">
                <button type="submit" class="pop-go" :disabled="createBusy">{{ createBusy ? '正在创建…' : '创建' }}</button>
                <button type="button" class="pop-stay" @click="createOpen = false">取消</button>
              </div>
            </form>
          </div>
        </div>
        <button type="button" class="logout" @click="logout">退出</button>
      </div>
      </div>
    </aside>

    <div class="stage">
      <div v-if="dragActive" class="drop-hint" aria-hidden="true">松开，加到这条消息里</div>

      <!-- boot 探测完成前不弹登录表单（authBooted）：否则每次刷新先闪一下登录页。 -->
      <form v-if="authBooted && !loggedIn" class="gate" @submit.prevent="doLogin">
        <div class="gate-copy">
          <span class="mark lg" aria-hidden="true">t</span>
          <h1>tako</h1>
          <p>登录之后可以对话、改助手、配这个工作区。刷新这个标签页，同一段对话还能接上。</p>
        </div>
        <div class="gate-card">
          <h2>登录</h2>
          <!-- 被系统踢回来 vs 自己退出：同一张表单，得说清是哪一种。 -->
          <p v-if="authExpired" class="auth-note">登录已过期，请重新登录</p>
          <label>
            邮箱或用户名
            <input v-model="account" type="text" name="identifier" autocomplete="username" required autofocus />
          </label>
          <label>
            密码
            <span class="secret">
              <input v-model="password" :type="showPassword ? 'text' : 'password'" autocomplete="current-password" required />
              <button type="button" class="ghost-link" @click="showPassword = !showPassword">{{ showPassword ? '隐藏' : '显示' }}</button>
            </span>
          </label>
          <button type="submit" class="primary" :disabled="authBusy">{{ authBusy ? '正在登录…' : '登录' }}</button>
          <p v-if="authError" class="auth-error" role="alert">{{ authError }}</p>
        </div>
      </form>

      <template v-else>
        <ProjectDiagnosticsView v-if="page === 'diagnostics'" :workspace-id="diagnosticWorkspaceId" />
        <template v-else>
        <Configure v-if="page === 'agents' || page === 'team'" :key="tenant.id" :page="configPage" />
        <SkillsView v-else-if="page === 'skills'" :key="tenant.id" @upload-tool="openToolsFor" />
        <TasksView
          v-else-if="page === 'tasks'"
          :key="tenant.id"
          :active-workspace-id="activeWorkspaceId"
          :active-session-id="sessionId"
          :focus-workspace-id="taskFocus.workspaceId"
          :focus-task-id="taskFocus.taskId"
          :focus-orchestration-id="taskFocus.orchestrationId"
          :focus-question-id="taskFocus.questionId"
          :focus-notification-id="taskFocus.notificationId"
          :focus-nonce="taskFocus.nonce"
          @open-session="openSessionFromProjects"
          @collapse="goPage('chat')"
        />
        <ToolsView v-else-if="page === 'tools'" :key="tenant.id" :prefill-name="toolsPrefill" />
        <ProjectsView
          v-else-if="page === 'projects'"
          :key="tenant.id"
          :active-workspace-id="activeWorkspaceId"
          :reload-nonce="projectsReloadNonce"
          @open-session="openSessionFromProjects"
          @new-chat="startChatInProject"
          @set-active="setActiveWorkspace"
          @session-deleted="onSessionDeleted"
          @workspace-deleted="onWorkspaceDeleted"
          @workspace-created="onWorkspaceCreated"
          @clear-active="setActiveWorkspace(null)"
        />

        <div v-show="page === 'chat'" class="chat-wrap">
        <div class="thread">
          <p v-if="sessionGone" class="session-gone" role="alert">{{ sessionGone }}</p>
          <!-- 有子代理才显示这条（doc/48 A4）：没有子代理时它白占一行，
               还带一个「展开」按钮诱导用户去点空的。
               列表在会话建立时就拉了（见下面 watch(sessionId)），所以这里判断得准。 -->
          <div
            v-if="sessionId && (subagents.length || subagentsLoading || subagentsError)"
            class="subagents"
          >
            <button type="button" class="subagent-bar" :aria-expanded="subagentsOpen" @click="toggleSubagents">
              <span>子代理 {{ subagents.length }}</span>
              <span v-if="subagentsLoading" class="spinner" aria-hidden="true"></span>
              <span class="sub-toggle">{{ subagentsOpen ? '收起' : '展开' }}</span>
            </button>
            <div v-if="subagentsOpen" class="subagent-panel">
              <p v-if="subagentsError" class="subagent-note error" role="alert">
                {{ subagentsError }}
                <button type="button" class="subagent-retry" @click="loadSubagents">重试</button>
              </p>
              <p v-else-if="subagentsLoading && !subagents.length" class="subagent-note">正在加载子代理档案…</p>
              <p v-else-if="!subagents.length" class="subagent-note">这场对话还没有子代理档案。</p>
              <ul v-else>
                <li v-for="sa in subagents" :key="sa.saId">
                  <div class="subagent-main">
                    <strong>{{ sa.agentName }}</strong>
                    <span class="subagent-id">{{ sa.saId }}</span>
                    <span class="subagent-time">{{ fmtDateTime(sa.createdAt) }}</span>
                  </div>
                  <span class="subagent-status" :class="sa.status">{{ subagentStatus(sa.status) }}</span>
                  <button v-if="sa.status === 'complete'" type="button" class="subagent-go" @click="continueSubagent(sa)">
                    继续
                  </button>
                </li>
              </ul>
            </div>
          </div>

          <section ref="listEl" class="list" @scroll="onScroll">
            <div v-if="!bubbles.length" class="empty">
              <p class="empty-kicker">对话</p>
              <h2>从一句话开始</h2>
              <p class="empty-hint">发出去之后，回复会逐字出现。往上滚可以翻更早的记录。</p>
              <div class="starters">
                <button v-for="s in starters" :key="s" type="button" @click="applyStarter(s)">{{ s }}</button>
              </div>
            </div>

            <div v-if="loadingOlder" class="older">
              <span class="spinner" aria-hidden="true"></span>正在加载更早的记录
            </div>
            <button
              v-else-if="bubbles.length && !atStart"
              type="button"
              class="older muted"
              @click="loadOlderFromHint"
            >
              上滚查看更早的记录
            </button>

            <article v-for="b in bubbles" :key="b.key" class="turn" :class="b.role">
              <!-- empty = 提问切出来的空段（doc/47 §5.5）：不画空气泡框，只留它挂的问题卡。
                   带工具卡的空段仍画框（卡必须有地方放）。 -->
              <div v-if="!b.empty || b.tools?.length" :class="['bubble', b.role, b.state]">
                <div class="bubble-main">
                  <template v-if="b.media?.length">
                    <template v-for="(m, i) in b.media" :key="`${b.key}:m${i}`">
                      <button
                        v-if="isImage(m) && mediaSrc[m.path]"
                        type="button"
                        class="media-btn"
                        :aria-label="`查看 ${mediaLabel(m)}`"
                        @click="lightbox = mediaSrc[m.path]"
                      >
                        <img class="bubble-media" :src="mediaSrc[m.path]" :alt="mediaLabel(m)" />
                      </button>
                      <p v-else class="bubble-file">
                        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" aria-hidden="true"><path d="M4 2.5h5l3 3V13.5H4z" stroke-linejoin="round" /><path d="M9 2.5V6h3.2" /></svg>
                        <span>{{ mediaLabel(m) }}</span>
                        <span class="file-meta">{{ m.mime }} · {{ fmtSize(m.size) }}</span>
                      </p>
                    </template>
                  </template>
                  <!-- markdown 渲染（doc/48 A1）：v6 契约写明「客户端按 markdown 渲染」，
                       此前是纯文本插值——模型的标题、表格、代码块全变成字面符号。
                       用 div 不用 p：markdown 会产出块级元素，<p> 装块级元素会被 HTML 解析器拆开。
                       v-memo：正文没变就别重算——否则流式输出时每个 token 到达都要把
                       **所有**气泡的 markdown 重新 parse + sanitize 一遍。
                       正文与工具卡谁在上按 toolsFirst 排（doc/59 §6）：runlog 的行序是
                       tool_call → tool_result → assistant，卡片先发生就先画。 -->
                  <!-- 思考区块（19v6-01 §2 的 kind=reasoning 帧）：只实时、不落库，收口由 runlog 重建气泡后消失。
                       思考是模型草稿，不走 markdown（半截符号会被渲染成乱码块）——纯文本插值 + pre-wrap 限高滚动。 -->
                  <details
                    v-if="b.role === 'assistant' && b.reasoning"
                    class="reasoning"
                    :open="b.reasoningOpen"
                    @toggle="onReasoningToggle(b, $event)"
                  >
                    <summary>思考过程</summary>
                    <div class="reasoning-body">{{ b.reasoning }}</div>
                  </details>
                  <template v-for="blk in bubbleBlocks(b)" :key="`${b.key}:${blk}`">
                    <div v-if="blk === 'text'" class="bubble-text" :class="MD_BODY_CLASS" v-html="renderSafe(b.text)" v-memo="[b.text]" />
                    <!-- 工具卡（doc/59）：每调一次工具一行，默认只露摘要；展开是参数与回执原文，
                         与模型当时看到的是同一份（不重新读盘）。失败把「错误：…」直接摆出来。 -->
                    <div v-else class="tool-cards">
                      <details
                        v-for="t in b.tools"
                        :key="t.callId"
                        class="tool-card"
                        :data-tool="t.name"
                        :data-state="toolCardState(t, b.state)"
                      >
                        <summary>
                          <span v-if="t.agent" class="tool-agent" title="子代理">{{ t.agent }}</span>
                          <span class="tool-name">{{ toolCardLabel(t) }}</span>
                          <span v-if="toolChip(t, b.state)" class="tool-chip" :class="{ fail: toolCardState(t, b.state) === 'failed' }">{{ toolChip(t, b.state) }}</span>
                        </summary>
                        <p v-if="toolCardFail(t)" class="tool-fail">{{ clipped(toolCardFail(t), TOOL_ARGS_CLIP) }}</p>
                        <pre v-if="t.args && t.args !== '{}'" class="tool-args">{{ clipped(t.args, TOOL_ARGS_CLIP) }}</pre>
                        <pre v-if="t.output !== undefined" class="tool-out">{{ clipped(t.output, TOOL_OUTPUT_CLIP) }}</pre>
                        <p v-else class="tool-wait">还没有回执。</p>
                      </details>
                    </div>
                  </template>
                  <!-- 等待指示（A1）：正文一个字符都还没出时才画点——出了正文有光标，
                       再挂三个点在正文下面会让人以为下一段马上到。旁边那行字说明在等什么、等了多久。 -->
                  <span
                    v-if="(b.state === 'streaming' || b.state === 'offline') && !b.text && !pendingAsks.length"
                    class="typing"
                    aria-label="正在生成"
                  >
                    <i></i><i></i><i></i>
                  </span>
                  <span v-if="!pendingAsks.length && bubbleStatus(b)" class="run-status">{{ bubbleStatus(b) }}</span>
                  <p v-if="b.state === 'offline'" class="note">拉不到帧，改看会话状态</p>
                  <p v-if="b.state === 'queued'" class="note">会话忙，这条还在排队</p>
                  <p v-if="b.state === 'stopped'" class="note">已停止，没有写进历史</p>
                  <p v-if="b.state === 'interrupted'" class="note">
                    {{ b.resumable === false ? '这次运行中断了，已不能再续，请重新发一条' : '这次运行中断了' }}
                  </p>
                  <button
                    v-if="b.state === 'interrupted' && b.resumable !== false"
                    type="button"
                    class="resume-btn"
                    @click="resumeRun(b)"
                  >继续这一轮</button>
                  <p v-if="b.state === 'error' && !b.text" class="note">失败，没有写进历史</p>
                </div>
              </div>
              <!-- 用量与复制是这一轮的元信息，不是正文（doc/51 §6）：
                   放进气泡里会跟着气泡宽度走，读起来像脚注；放外面两者都不再挤正文。 -->
              <div
                v-if="b.text || (b.role === 'assistant' && (b.usage || b.usageUnknown))"
                class="bubble-meta"
                :class="b.role"
              >
                <span v-if="b.role === 'assistant' && b.usage" class="usage" :class="usageClass(b.usage)">{{ usageText(b.usage) }}</span>
                <span v-else-if="b.role === 'assistant' && b.usageUnknown" class="usage">用量 ?</span>
                <button
                  v-if="b.text"
                  type="button"
                  class="copy"
                  @click="copyBubble(b.key, b.text)"
                >{{ copyFailedKey === b.key ? '复制失败' : copiedKey === b.key ? '已复制' : '复制' }}</button>
              </div>

              <!-- 改动的文件（doc/78）：只挂助手气泡最后一段，清单由服务端从 runlog 派生；
                   点开在右侧文件标签里查看。 -->
              <RunChangedFiles
                v-if="b.role === 'assistant' && b.runId && !b.segmentCallId"
                :run-id="b.runId"
                :state="b.state"
                @open="openDockFile"
              />

              <!-- Flow 结果文件引用（doc/89）：file_ref 日志行解析而来（实时收口与历史
                   回放同一渲染路径）；点开右侧文件预览，预览顶部是完整逻辑路径 + 一键复制。 -->
              <button
                v-if="b.fileRef"
                type="button"
                class="file-ref"
                :title="b.fileRef.path"
                @click="openDockFile(b.fileRef.path)"
              >
                <span class="file-ref-icon" aria-hidden="true">🗎</span>
                <span class="file-ref-text">
                  <span class="file-ref-title">{{ b.fileRef.title }}</span>
                  <span class="file-ref-path">{{ b.fileRef.path }}</span>
                </span>
              </button>

              <!-- 问答记录（doc/47 §5.2）：互动本身在底部 dock，这里留的是可回看的档案。
                   方案按文档渲染（标题/列表/代码），问题连同选项与答案一起留档。 -->
              <div v-if="b.questions?.length" class="qa-stack">
                <template v-for="q in b.questions" :key="q.id">
                  <div :class="['qa-card', q.kind, q.status]">
                    <header class="qa-head">
                      <span class="qa-kind">{{ q.kind === 'plan' ? 'Plan' : q.kind === 'install' ? '安装' : '问题' }}</span>
                      <span :class="['qa-chip', q.status, q.decision]">{{ askStatusLabel(q) }}</span>
                    </header>
                    <template v-if="q.kind === 'plan'">
                      <PlanDoc v-if="q.text" :text="q.text" />
                    </template>
                    <template v-else-if="q.kind === 'install'">
                      <!-- 安装卡只从行 args 重建（D24）：刷新后仍能看清装的是什么、结果是什么。 -->
                      <SkillInstallCard
                        :q="q"
                        :can-approve="canApproveSkills"
                        :seen="sourceSeenInSession(q.install?.source)"
                        :live="b.state === 'streaming' || b.state === 'offline'"
                      />
                    </template>
                    <template v-else>
                      <p class="qa-question">{{ q.text }}</p>
                      <ul v-if="q.options.length" class="qa-opts">
                        <li
                          v-for="(opt, i) in q.options"
                          :key="`${q.id}:o${i}`"
                          :class="{ picked: q.status === 'answered' && q.submitted === opt }"
                        >
                          <span class="qa-num">{{ i + 1 }}</span>
                          <span>{{ opt }}</span>
                        </li>
                      </ul>
                    </template>
                    <!-- 方案审批的结论留在卡里（它不是自由文本）；问题的答案画成右侧用户气泡（doc/47 §5.5）。 -->
                    <p v-if="q.status === 'answered' && q.kind === 'plan'" class="qa-answer">
                      <template v-if="q.decision === 'revise'">已退回修改{{ q.submitted ? `：${q.submitted}` : '' }}</template>
                      <template v-else>已批准执行{{ q.submitted ? '（按你改写后的方案）' : '' }}</template>
                    </p>
                    <p v-else-if="q.status === 'stale' && q.kind !== 'install'" class="qa-note">这条已经失效，引擎重启后没有恢复等待。</p>
                    <p v-if="q.error" class="qa-note error">{{ q.error }}</p>
                  </div>
                  <!-- 人对提问的回答独立成一个用户气泡：问答的痕迹不再混在 agent 正文里。 -->
                  <div v-if="q.kind === 'question' && q.status === 'answered'" class="qa-answer-bubble">
                    <div class="bubble user done">
                      <div class="bubble-main"><p>{{ q.submitted || '（空）' }}</p></div>
                    </div>
                  </div>
                </template>
              </div>
            </article>
          </section>

          <p v-if="attachNotice" class="attach-notice" role="alert">{{ attachNotice }}</p>

          <!-- 看板（doc/41 §5.2）：跟 kimi 的 Todo 面板一样挂在输入区上方，
               完成数/总数/折叠都在前端算，模型的眼睛仍看同一份紧凑文本。 -->
          <section v-if="todoRows.length" class="todo-dock" aria-label="任务看板">
            <button type="button" class="todo-head" :aria-expanded="todoOpen" @click="todoOpen = !todoOpen">
              <span class="todo-title">Todo</span>
              <span class="todo-count">{{ todoDone }}/{{ todoRows.length }}</span>
              <span class="todo-meter" aria-hidden="true"><i :style="{ width: `${todoPercent}%` }"></i></span>
              <span class="todo-chev">{{ todoOpen ? '收起' : '展开' }}</span>
            </button>
            <ul v-if="todoOpen">
              <li v-for="row in todoShown" :key="row.no" :class="['todo-row', row.status]">
                <span class="todo-icon" aria-hidden="true">{{ todoIcon(row.status) }}</span>
                <span class="todo-subject">{{ row.subject }}</span>
                <span class="todo-status">{{ todoLabel(row.status) }}</span>
              </li>
              <li v-if="todoHidden > 0 || todoExpanded" class="todo-more">
                <button type="button" @click="todoExpanded = !todoExpanded">
                  {{ todoExpanded ? '收起' : `+${todoHidden} 项` }}
                </button>
              </li>
            </ul>
          </section>

          <!-- 等人面板（doc/47 §5.2）：run 挂起在这一行时顶掉输入框——提问就是这一轮的输入。
               问题：编号选项 + 其他（自由文本）；方案：批准 / 编辑后批准 / 退回修改。 -->
          <aside
            v-if="ask"
            ref="askEl"
            :class="['ask-dock', ask.q.kind]"
            tabindex="-1"
            @keydown="onAskKeydown"
          >
            <header class="ask-dock-head">
              <span class="ask-kicker">{{ ask.q.kind === 'plan' ? '方案审核' : ask.q.kind === 'install' ? '安装确认' : '需要你确认' }}</span>
              <span :class="['qa-chip', ask.q.status, ask.q.decision]">{{ askStatusLabel(ask.q) }}</span>
              <div v-if="pendingAsks.length > 1" class="ask-nav">
                <button type="button" :disabled="askIndex <= 0" aria-label="上一条" @click="moveAsk(-1)">‹</button>
                <span>{{ askIndex + 1 }} / {{ pendingAsks.length }}</span>
                <button type="button" :disabled="askIndex >= pendingAsks.length - 1" aria-label="下一条" @click="moveAsk(1)">›</button>
              </div>
              <!-- 等待期间 composer 被这个面板顶掉，没有出口就只剩等。 -->
              <span v-if="stopError" class="hint stop-fail ask-stop-fail" role="alert">{{ stopError }}</span>
              <button
                v-if="ask.bubble.runId || canStop"
                type="button"
                class="stop-btn ask-stop"
                :disabled="stopping || !canStop"
                @click="stopCurrent(ask.bubble)"
              >{{ stopping ? '正在停止…' : '停止' }}</button>
            </header>

            <template v-if="ask.q.kind === 'question'">
              <p class="ask-question">{{ ask.q.text }}</p>
              <ol v-if="ask.q.options.length" class="ask-options">
                <li v-for="(opt, i) in ask.q.options" :key="`${ask.q.id}:o${i}`">
                  <button
                    type="button"
                    :class="['ask-option', { on: askPick === i }]"
                    :aria-pressed="askPick === i"
                    @click="pickOption(i)"
                  >
                    <span class="ask-num">→ [{{ i + 1 }}]</span>
                    <span class="ask-opt-text">{{ opt }}</span>
                    <span class="ask-check" aria-hidden="true">{{ askPick === i ? '✓' : '' }}</span>
                  </button>
                </li>
              </ol>
              <div class="ask-other" :class="{ on: askPick < 0 && askDraft.trim() !== '' }">
                <span class="ask-num">{{ ask.q.options.length ? '其他' : '回答' }}</span>
                <textarea
                  ref="askTextEl"
                  v-model="askDraft"
                  rows="2"
                  :placeholder="ask.q.options.length ? '都不是？直接写你的回答…' : '写你的回答…'"
                  @focus="askPick = -1"
                  @keydown="onAskTextKeydown"
                ></textarea>
              </div>
              <p v-if="ask.q.error" class="ask-error" role="alert">{{ ask.q.error }}</p>
              <footer class="ask-foot">
                <span class="ask-hint">数字键选择 · Enter 提交 · Shift+Enter 换行</span>
                <button type="button" class="ask-btn primary" :disabled="!askAnswerReady || askBusy" @click="submitAsk">
                  {{ askBusy ? '正在提交…' : '提交' }}
                </button>
              </footer>
            </template>

            <!-- 安装确认（doc/52 D24）：程序卡片，只吃帧 args 的候选全表与选中集；
                 模型正文里的任何「安装」按钮都不在这里出现。 -->
            <template v-else-if="ask.q.kind === 'install'">
              <SkillInstallCard
                :q="ask.q"
                :can-approve="canApproveSkills"
                :seen="sourceSeenInSession(ask.q.install?.source)"
                :busy="askBusy"
                live
                interactive
                @approve="answerInstall('approve')"
                @cancel="answerInstall('cancel')"
              />
            </template>

            <template v-else>
              <p class="ask-lede">方案在上方。批准后开始执行；退回修改会按你的意见重写方案再提交。</p>

              <template v-if="askMode === 'edit'">
                <textarea
                  ref="askTextEl"
                  v-model="askDraft"
                  class="ask-textarea"
                  rows="12"
                  @keydown="onAskTextKeydown"
                ></textarea>
                <footer class="ask-foot">
                  <span class="ask-hint">在原文上改；Enter 批准 · Shift+Enter 换行</span>
                  <button type="button" class="ask-btn ghost" @click="askMode = 'answer'">取消</button>
                  <button
                    type="button"
                    class="ask-btn primary"
                    :disabled="!askDraft.trim() || askBusy"
                    @click="submitAsk"
                  >按改后的方案批准</button>
                </footer>
              </template>

              <template v-else-if="askMode === 'revise'">
                <textarea
                  ref="askTextEl"
                  v-model="askDraft"
                  class="ask-textarea"
                  rows="4"
                  placeholder="哪里要改？（可以留空，只退回重做）"
                  @keydown="onAskTextKeydown"
                ></textarea>
                <p v-if="ask.q.error" class="ask-error" role="alert">{{ ask.q.error }}</p>
                <footer class="ask-foot">
                  <span class="ask-hint">Enter 退回 · Shift+Enter 换行</span>
                  <button type="button" class="ask-btn ghost" @click="askMode = 'answer'">取消</button>
                  <button type="button" class="ask-btn danger" :disabled="askBusy" @click="submitAsk">
                    {{ askBusy ? '正在提交…' : '退回修改' }}
                  </button>
                </footer>
              </template>

              <footer v-else class="ask-foot">
                <span v-if="ask.q.error" class="ask-error" role="alert">{{ ask.q.error }}</span>
                <span v-else class="ask-hint">Enter 批准</span>
                <button type="button" class="ask-btn ghost" @click="startPlanRevise">退回修改</button>
                <button type="button" class="ask-btn ghost" @click="startPlanEdit">编辑后批准</button>
                <button type="button" class="ask-btn primary" :disabled="askBusy" @click="submitAsk">
                  {{ askBusy ? '正在提交…' : '批准执行' }}
                </button>
              </footer>
            </template>
          </aside>

          <template v-else>
          <div v-if="flowWaitingNotices.length" class="flow-waiting-row">
            <FlowWaitingNotice
              v-for="notice in flowWaitingNotices"
              :key="notice.flowId"
              :flow-id="notice.flowId"
              :title="notice.title"
              :session-id="notice.sessionId"
              @goto-recovery="gotoFlowRecovery"
            />
          </div>
          <form class="composer" @submit.prevent="onSend">
            <!-- 高度拖动条（composer-resize）：参照形态是卡片上沿正中一条白色短条。
                 往上拖长高、往下拖变矮，双击回到自动高度。 -->
            <div
              class="composer-grip"
              role="separator"
              aria-orientation="horizontal"
              aria-label="拖动调整输入框高度，双击恢复"
              title="向上拖放大输入框，双击恢复自动高度"
              @pointerdown="onGripDown"
              @pointermove="onGripMove"
              @pointerup="onGripUp"
              @pointercancel="onGripUp"
              @dblclick="resetComposerHeight"
            />
            <!-- 斜杠菜单（doc/85 §12.2）：输入框以「/」开头且还没打空格时，在上方列出 /flow。
                 agent 是默认方式，不列入菜单。它只负责选模式；选中后把「/flow 」写回正文，
                 发送时由 chat.ts 的 send() 剥掉指令本体。 -->
            <div v-if="slashVisible" class="slash-menu" role="listbox" aria-label="执行方式">
              <button
                v-for="(m, i) in slashMatches"
                :key="m.mode"
                type="button"
                role="option"
                :aria-selected="i === slashIndex"
                :class="['slash-item', { on: i === slashIndex }]"
                @mouseenter="slashIndex = i"
                @mousedown.prevent="applySlashCommand(m.mode)"
              >
                <span class="slash-label">{{ m.label }}</span>
                <span class="slash-desc">{{ m.desc }}</span>
              </button>
              <p class="slash-hint">继续打字过滤 · ↑↓ 选择 · Enter 选中 · Esc 关闭</p>
            </div>
            <input
              ref="fileEl"
              type="file"
              accept="image/*,image/heic,image/heif,.heic,.heif,application/pdf,audio/*,video/*"
              multiple
              hidden
              @change="onPickFiles"
            />
            <div v-if="attachments.length" class="chips">
              <span v-for="(a, i) in attachments" :key="i" class="chip">
                <img v-if="attachmentPreview(a.img.mime, a.img.dataBase64)" :src="attachmentPreview(a.img.mime, a.img.dataBase64)" alt="" />
                <span class="chip-name">{{ a.name }}</span>
                <button type="button" class="chip-x" aria-label="移除附件" @click="removeAttachment(i)">×</button>
              </span>
            </div>
            <textarea
              ref="composerEl"
              v-model="draft"
              rows="3"
              enterkeyhint="send"
              :style="composerMin ? { minHeight: `${composerMin}px` } : undefined"
              :placeholder="pending.length ? `还有 ${pending.length} 条在排队，这轮结束后自动发出` : '写一条消息，或输入 / 选择执行方式'"
              aria-label="消息"
              @keydown="onDraftKeydown"
              @paste="onPaste"
            />
            <div
              v-if="netApprovals.some((c) => !sessionId || c.sessionId === sessionId)"
              class="net-approval-stack"
              role="region"
              aria-label="联网审批"
            >
              <div
                v-for="card in netApprovals.filter((c) => !sessionId || c.sessionId === sessionId)"
                :key="card.approvalId"
                class="net-approval-card"
              >
                <div class="net-approval-body">
                  <b>Flow 想联网</b>
                  <span>{{ card.agentName || 'agent' }} · {{ card.flowId }}</span>
                  <span class="net-approval-policy">{{ card.policy === 'ask_each' ? '联网前确认' : '自主模式·首次' }}</span>
                </div>
                <div class="net-approval-actions">
                  <button
                    type="button"
                    class="net-allow"
                    :disabled="netApprovalBusy === card.approvalId"
                    @click="decideNetApproval(card.approvalId, 'allow')"
                  >允许联网</button>
                  <button
                    type="button"
                    class="net-deny"
                    :disabled="netApprovalBusy === card.approvalId"
                    @click="decideNetApproval(card.approvalId, 'deny')"
                  >拒绝</button>
                </div>
              </div>
              <p v-if="netApprovalError" class="net-approval-error" role="alert">{{ netApprovalError }}</p>
            </div>
            <div class="composer-bar">
              <!-- 空对话的落点（A3b）：发过消息后会话已由服务端绑定项目，选择器收起。 -->
              <label v-if="!sessionId && landingOptions.length" class="landing-pick">
                <span>项目</span>
                <select
                  :value="landingValue"
                  aria-label="新对话落在哪个项目"
                  @change="onPickLanding"
                  @keydown.enter.prevent
                >
                  <option v-for="w in landingOptions" :key="w.id" :value="w.id">
                    {{ w.name }}{{ w.isDefault ? '（默认）' : '' }}
                  </option>
                </select>
              </label>
              <div ref="netModeEl" class="net-mode">
                <button
                  type="button"
                  class="net-mode-chip"
                  :aria-expanded="networkMenuOpen"
                  aria-haspopup="listbox"
                  @click="networkMenuOpen = !networkMenuOpen"
                >
                  <span class="net-mode-chip-icon" aria-hidden="true">{{ networkModeIcon }}</span>
                  <span>{{ networkModeLabel }}</span>
                  <svg class="net-mode-chip-chev" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                    <path d="M4 6.5 8 10.5 12 6.5" />
                  </svg>
                </button>
                <!-- 联网模式菜单（95-flow-net-hitl §5）：锚在 chip 上方的小浮层（2026-11-28
                     参考图定的形态——行 = 图标 + 标题 + 描述，当前项右侧打勾），不是接管
                     整个输入框的层。点 chip 与浮层之外收起（onDocPointer 的 netModeEl 判）。 -->
                <div v-if="networkMenuOpen" class="net-mode-menu" role="listbox" aria-label="联网策略">
                  <button
                    v-for="m in NETWORK_MODES"
                    :key="m.mode"
                    type="button"
                    role="option"
                    :aria-selected="networkMode === m.mode"
                    :class="['net-mode-item', { on: networkMode === m.mode }]"
                    @click="pickNetworkMode(m.mode)"
                  >
                    <span class="net-mode-item-icon" aria-hidden="true">{{ m.icon }}</span>
                    <span class="net-mode-item-text">
                      <span class="net-mode-label">{{ m.label }}</span>
                      <span class="net-mode-desc">{{ m.desc }}</span>
                    </span>
                    <svg v-if="networkMode === m.mode" class="net-mode-check" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                      <path d="M3 8.5 6.5 12 13 4.5" />
                    </svg>
                  </button>
                </div>
              </div>
              <button
                type="button"
                class="icon-btn"
                :disabled="attachments.length >= MAX_ATTACH"
                aria-label="添加图片或文件"
                title="添加图片或文件。选不了「照片」时，可以从照片 app 拖进来，也可以直接粘贴。"
                @click="fileEl?.click()"
              >
                <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" aria-hidden="true">
                  <path d="M13.2 7.6 8 12.8a3.4 3.4 0 0 1-4.8-4.8l5.4-5.4a2.3 2.3 0 0 1 3.2 3.2l-5.4 5.4a1.1 1.1 0 0 1-1.6-1.6L9.6 4.8" />
                </svg>
              </button>
              <span v-if="pending.length" class="hint queue">排队 {{ pending.length }}</span>
              <span v-else-if="busy" class="hint live">正在回复</span>
              <span v-else class="hint">Enter 发送 · Shift+Enter 换行 · 可粘贴图片</span>
              <span v-if="stopError" class="hint stop-fail" role="alert">{{ stopError }}</span>
              <!-- 叫停这一轮（doc/48 A3）：引擎端点早就有，前端一直没接。
                   runId 还没回来（投递在飞）时按钮先占位、标明「正在启动…」——点了没反应
                   比没有按钮更让人糊涂。 -->
              <button
                v-if="busy || canStop"
                type="button"
                class="stop-btn"
                :disabled="stopping || !canStop"
                @click="stopCurrent()"
              >{{ stopping ? '正在停止…' : canStop ? '停止' : '正在启动…' }}</button>
              <button type="submit" class="send" :disabled="!draft.trim() && !attachments.length" aria-label="发送">
                <svg viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path d="M10 16.2V4.4M5.2 8.8 10 4l4.8 4.8" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" fill="none" />
                </svg>
              </button>
            </div>
          </form>
          </template>
          <button v-if="!pinned && bubbles.length && !ask" type="button" class="jump" @click="jumpBottom">回到最新</button>
        </div>
        <!-- Dynamic Workflow / Flow（doc/85 §12.2）：本会话/本项目的 Flow 卡 + 右侧详情面板。
             斜杠在 composer 输入时由 chat.ts 识别；卡片点击在 >860px 打开右侧 Flow 标签、
             ≤860px 全屏 Dialog，两种容器复用同一个 FlowView。 -->
        <FlowDock
          v-if="page === 'chat' && (activeWorkspaceId || sessionId || flowFocus.flowId)"
          :workspace-id="activeWorkspaceId || ''"
          :session-id="sessionId || ''"
          :can-write="canWriteFlows"
          :flow-focus="flowFocus"
          @open-file="openDockFile"
          @open-flow="openFlowDetail"
          @goto-recovery="gotoFlowRecovery"
          @open-task="openFlowTask"
          @new-flow="prepareIndependentFlow"
        />

        <!-- 右侧工作区（doc/78）：项目目录 / 任务 / Todo 三个固定标签 + 临时文件标签；
             收起后是窄轨，三个入口都还在。≤860px 整体隐藏，移动端仍走左侧「任务」入口。 -->
        <ChatDock
          v-if="page === 'chat' && attentionWorkspaceId"
          :workspace-id="attentionWorkspaceId"
          :session-id="sessionId"
          :open="taskDockOpen"
          :attention-items="attentionItems"
          :reload-nonce="dockReloadNonce"
          :dock-focus="dockFocus"
          :file-request="dockFileRequest"
          :tree-refresh-nonce="treeRefreshNonce"
          :todo-run-id="latestRunId"
          :board-text="latestBoardText"
          @update:open="taskDockOpen = $event"
          @attention="openAttentionInline"
          @open-session="openSessionFromProjects"
        />
        </div>
        </template>
      </template>
    </div>

    <!-- 灯箱：Esc 之外要有能点的出口（触屏没有 Esc）；点图在「适应窗口 / 原始大小」间切换。 -->
    <div v-if="lightbox && !directDiagnostic" class="lightbox" role="dialog" aria-label="查看图片" @click="lightbox = ''">
      <img
        :src="lightbox"
        alt=""
        :class="{ zoomed: lightboxZoom }"
        @click.stop="lightboxZoom = !lightboxZoom"
      />
      <button type="button" class="lightbox-close" aria-label="关闭" @click="lightbox = ''">×</button>
    </div>

    <!-- 侧栏右键菜单（doc/50）：项目行与对话行共用；key 随目标换而重挂，内部「菜单 ↔ 网格」态复位。 -->
    <TreeContextMenu
      v-if="treeMenu"
      :key="treeMenuKey"
      :x="treeMenu.x"
      :y="treeMenu.y"
      :current-icon="treeMenuCurrentIcon"
      :can-delete="treeMenuCanDelete"
      :can-diagnose="treeMenuCanDiagnose"
      :busy="treeMenuBusy"
      :error="treeMenuError"
      @change-icon="onTreeMenuIcon"
      @diagnose="onTreeMenuDiagnose"
      @remove="askTreeDelete"
      @close="closeTreeMenu"
    />

    <!-- 侧栏删除确认：语义与项目页同一套（软删可找回；项目级联名单进确认文案）。 -->
    <ConfirmDialog
      v-if="treeDelete"
      :title="treeDeleteTitle"
      :body="treeDeleteBody"
      :busy="treeDeleteBusy"
      :error="treeDeleteError"
      @confirm="confirmTreeDelete"
      @cancel="cancelTreeDelete"
    />

    <!-- 侧栏「新建项目」弹窗：接口与项目页同一个 POST /api/workspaces。 -->
    <CreateProjectDialog
      v-if="projCreateOpen"
      :busy="projCreateBusy"
      :error="projCreateError"
      @confirm="confirmProjectCreate"
      @cancel="closeProjectCreate"
    />

    <span class="sr-only" aria-live="polite">{{ copyFailedKey ? '复制失败' : copiedKey ? '已复制' : '' }}</span>
  </div>
</template>

<style scoped>
.app {
  height: 100%;
  display: flex;
  background: var(--bg);
}

/* 三段式（doc/51 §4）：head（品牌/新对话/导航）、tree（唯一可伸缩）、foot（账户钉底）。
   底栏不再用 margin-top:auto——那会在树比视口高时把账户卡叠在会话上。 */
.rail {
  width: 15.5rem;
  flex: none;
  display: grid;
  grid-template-rows: auto auto auto minmax(0, 1fr) auto;
  gap: 0.7rem;
  padding: 0.95rem 0.85rem 0.8rem;
  background: var(--sidebar);
  border-right: 1px solid var(--line);
}

/* 收起侧栏（桌面）：只剩图标条，形态对齐右侧两条窄轨。
   会话树装不下就藏；导航字藏图标留（font-size:0 不影响定尺寸的 svg）；
   点击导航/新对话/头像先展开再动作（脚本 railGo/railNewSession/railMenu）。 */
.rail-fold {
  margin-left: auto;
  width: 1.4rem;
  height: 1.4rem;
  border: 0;
  background: none;
  color: var(--muted);
  font-size: 0.95rem;
  line-height: 1;
  cursor: pointer;
  border-radius: var(--radius-control);
  display: grid;
  place-items: center;
  padding: 0;
}
.rail-fold:hover { color: var(--ink); background: var(--hover); }
@media (min-width: 861px) {
  .rail.collapsed {
    width: 3.8rem;
    padding: 0.95rem 0.2rem 0.8rem;
    grid-template-rows: auto auto minmax(0, 1fr) auto;
  }
  /* 品牌行保持横排：logo 在左、铃铛紧贴其右，展开按钮钉最右（不另起一行）。
     三件合计须 ≤ 内容宽 3.4rem，否则展开按钮溢出 rail 被主面板盖住点不到。 */
  .rail.collapsed .brand { gap: 0; padding: 0; justify-content: space-between; }
  .rail.collapsed .brand > div:not(.brand-flow) { display: none; }
  .rail.collapsed .brand-flow { margin-left: 0; margin-right: auto; }
  .rail.collapsed .brand-flow :deep(.fn-bell) { width: 1.1rem; height: 1.1rem; }
  .rail.collapsed .mark { width: 1.1rem; height: 1.1rem; font-size: 0.7rem; }
  .rail.collapsed .rail-fold { margin-left: 0; width: 1.1rem; height: 1.1rem; font-size: 0.75rem; }
  .rail.collapsed .new-chat { font-size: 0; gap: 0; padding: 0; }
  .rail.collapsed .menu-btn { display: none; }
  .rail.collapsed .nav button { font-size: 0; gap: 0; justify-content: center; padding: 0 0.65rem; position: relative; }
  .rail.collapsed .nav button.nav-task-toggle { display: none; }
  .rail.collapsed .nav-attn { display: none; }
  .rail.collapsed .nav-badge {
    position: absolute;
    top: 1px;
    right: 1px;
    margin: 0;
    min-width: 0.95rem;
    height: 0.95rem;
    font-size: 9px;
    line-height: 0.95rem;
  }
  .rail.collapsed .recent { display: none; }
  .rail.collapsed .rail-foot { flex-direction: column; gap: 0.35rem; align-items: center; }
  .rail.collapsed .switcher { flex: none; }
  .rail.collapsed .switcher-btn { padding: 0; justify-content: center; }
  .rail.collapsed .switcher-btn .who,
  .rail.collapsed .chevron,
  .rail.collapsed .logout { display: none; }
}

/* 桌面端抽屉外壳透明：nav / 树 / 账户仍是 .rail 网格的直接成员。
   窄屏才把同一份 DOM 变成浮层（doc/51 §5）。 */
.rail-body { display: contents; }
.menu-btn,
.drawer-backdrop { display: none; }

.brand,
.rail-foot,
.nav button,
.new-chat,
.composer-bar,
.note,
.older,
.chip,
.bubble-file {
  display: flex;
  align-items: center;
}

.brand {
  gap: 0.65rem;
  padding: 0 0.35rem;
}
.brand strong {
  display: block;
  font-size: 0.98rem;
  letter-spacing: 0.04em;
}
.brand-sub,
.who span,
.hint,
.file-meta {
  color: var(--muted);
  font-size: 0.75rem;
}

/* Flow 通知进品牌行：收成纯铃铛图标 + 角标，紧挨品牌文字（偏 tako 一侧）；
   折叠箭头靠自己的 margin-left:auto 钉在最右。
   注意 brand-flow 与 flow-notifications 是同一个元素（class 落在组件根上），
   覆盖根样式必须写 .brand-flow 本身，不能写成 .brand-flow :deep(...) 后代选择器。 */
.brand-flow {
  flex: none;
  width: auto;
}
.brand-flow :deep(.fn-bell) {
  position: relative;
  width: 1.7rem;
  height: 1.7rem;
  padding: 0;
  justify-content: center;
}
.brand-flow :deep(.fn-label) {
  display: none;
}
.brand-flow :deep(.fn-badge) {
  position: absolute;
  top: -2px;
  right: -3px;
  margin: 0;
  min-width: 0.95rem;
  height: 0.95rem;
  font-size: 9px;
  line-height: 0.95rem;
}

.mark {
  width: 1.85rem;
  height: 1.85rem;
  display: grid;
  place-items: center;
  border-radius: var(--radius-control);
  background: var(--ink);
  color: var(--on-ink);
  font-weight: 650;
  letter-spacing: -0.03em;
}
.mark.lg {
  width: 2.6rem;
  height: 2.6rem;
  border-radius: 0.8rem;
  font-size: 1.25rem;
}

.new-chat,
.primary,
.send,
.pop-go {
  border: 0;
  background: var(--accent);
  color: #fff;
}
.new-wrap { position: relative; }
.new-chat {
  gap: 0.4rem;
  justify-content: center;
  height: 32px;
  border-radius: var(--radius-control);
  padding: 0 0.8rem;
  font-size: var(--text-sm);
  font-weight: 500;
}
.new-chat svg {
  width: 0.9rem;
  height: 0.9rem;
}
.new-chat:hover,
.primary:hover:not(:disabled),
.send:hover:not(:disabled) {
  background: var(--accent-ink);
}

.pop {
  position: absolute;
  z-index: 6;
  top: 0;
  left: calc(100% + 0.55rem);
  width: 16rem;
  background: var(--bg-raised);
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-panel);
  padding: 0.75rem;
  box-shadow: var(--shadow);
}
.pop p {
  margin: 0 0 0.65rem;
  font-size: 0.82rem;
  line-height: 1.55;
}
.pop-actions {
  display: flex;
  gap: 0.4rem;
}
.pop-go,
.pop-stay,
.logout,
.icon-btn,
.jump,
.ghost-link {
  border-radius: var(--radius-control);
  font-size: var(--text-sm);
}
.pop-go,
.pop-stay {
  border: 0;
  height: 28px;
  padding: 0 0.7rem;
}
.pop-stay,
.logout,
.icon-btn,
.jump {
  background: var(--bg-raised);
  color: var(--ink-soft);
  border: 1px solid var(--line-strong);
}
.pop-stay:hover,
.logout:hover,
.icon-btn:hover:not(:disabled),
.jump:hover {
  background: var(--hover);
  border-color: var(--line-strong);
}

.nav {
  display: flex;
  flex-direction: column;
  gap: 0.05rem;
}
.nav button {
  gap: 0.55rem;
  width: 100%;
  height: 32px;
  text-align: left;
  border: 0;
  background: transparent;
  color: var(--ink-soft);
  border-radius: var(--radius-control);
  padding: 0 0.65rem;
  font-size: var(--text-sm);
}
.nav button svg {
  width: 1rem;
  height: 1rem;
  flex: none;
}
.nav button.on {
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.nav button:hover:not(.on) {
  background: var(--hover);
}

/* 任务入口：主按钮切页，右侧箭头展开处理项（doc/72 §7.1）。 */
.nav-task {
  display: flex;
  align-items: center;
  gap: 0.1rem;
}
.nav button.nav-task-main {
  flex: 1;
  width: auto;
}
.nav button.nav-task-toggle {
  width: 1.7rem;
  flex: none;
  justify-content: center;
  padding: 0;
}
.nav button.nav-task-toggle svg {
  width: 0.8rem;
  height: 0.8rem;
  transition: transform 0.15s ease;
}
.nav button.nav-task-toggle[aria-expanded='true'] svg {
  transform: rotate(180deg);
}
.nav-badge {
  margin-left: auto;
  min-width: 1.15rem;
  height: 1.15rem;
  padding: 0 0.3rem;
  border-radius: 999px;
  background: var(--accent);
  color: #fff;
  font-size: 10px;
  line-height: 1.15rem;
  text-align: center;
}
.nav-attn {
  list-style: none;
  margin: 0.1rem 0 0.25rem;
  padding: 0 0 0 0.35rem;
  display: flex;
  flex-direction: column;
  gap: 0.05rem;
}
.attn-note {
  padding: 0.15rem 0.55rem;
  color: var(--muted);
  font-size: var(--text-xs);
}
.attn-note.error { color: #b91c1c; }
/* 处理项是两行文本：要压过 .nav button 的固定 32px 高与居中，否则第二行被裁掉。 */
.nav button.attn-item {
  display: flex;
  flex-direction: column;
  align-items: stretch;
  justify-content: center;
  gap: 0.1rem;
  height: auto;
  min-height: 2rem;
  width: 100%;
  padding: 0.3rem 0.55rem;
  border: 0;
  border-radius: var(--radius-control);
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.attn-item:hover { background: var(--hover); }
.attn-title,
.attn-kind {
  /* 整行是一个点击目标：子 span 不接管指针，否则中心点判定会被子元素挡住。 */
  pointer-events: none;
}
.attn-title {
  font-size: var(--text-xs);
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.attn-kind {
  font-size: 10px;
  color: var(--muted);
}

.rail-foot {
  margin-top: 0;
  gap: 0.55rem;
  padding: 0.55rem 0.2rem 0;
  border-top: 1px solid var(--line);
  border-radius: 0;
  background: transparent;
}
.avatar {
  width: 1.9rem;
  height: 1.9rem;
  flex: none;
  display: grid;
  place-items: center;
  border-radius: 50%;
  background: var(--accent-soft);
  color: var(--accent-ink);
  font-size: 0.82rem;
  font-weight: 650;
}
.who {
  min-width: 0;
  flex: 1;
}
.chip-name {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 0.82rem;
}
/* 工作区名**不截断**（doc/48 A5）：它是用户区分「我在哪个工作区」的唯一标识，
   截成 a7-envelope... 之后多开一个工作区就分不出来了。换成换行显示，不撑破侧边栏。 */
.who strong {
  display: block;
  font-size: 0.82rem;
  line-height: 1.3;
  overflow-wrap: anywhere;
}

/* 最近会话（doc/48 A2） */
.recent {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
  min-height: 0;
  overflow: hidden;
}
.recent-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.5rem;
  padding: 0 0.45rem;
  color: var(--muted);
  font-size: var(--text-xs);
  letter-spacing: 0.08em;
  /* 头部自己也预留一条与 .tree 相同的滚动条槽（经典滚动条环境会把行 ＋ 推左）：
     有了这条槽，头部 ＋ 与项目行 ＋ 的右缘在「有/无滚动条」两种环境都落在同一条线。 */
  overflow: hidden;
  scrollbar-gutter: stable;
}
.recent-retry {
  border: 0;
  background: transparent;
  padding: 0;
  font-size: var(--text-xs);
  color: var(--accent-ink);
}
/* 头部右侧动作组（重试 + ＋新建项目）：包一层避免 space-between 把中间孩子挤到居中。 */
.recent-actions {
  display: flex;
  align-items: center;
  gap: 0.15rem;
}
/* ＋ 新建项目：与项目行的 .tree-new 同一个尺寸盒子，看起来是同一颗按钮；
   负右 margin 抵掉 .recent-head 的右内边距，让右缘与行 ＋ 对齐
   （滚动条槽差已由 .recent-head 的 scrollbar-gutter 同步预留）。 */
.recent-new {
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--muted);
  font-size: 0.95rem;
  line-height: 1;
  margin-right: -0.45rem;
}
.recent-new:hover {
  background: var(--hover);
  color: var(--accent-ink);
}
.recent-note {
  margin: 0;
  padding: 0 0.45rem;
  color: var(--muted);
  font-size: var(--text-xs);
}
.recent-note.error {
  color: var(--danger);
}
.recent-list {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  /* 行高固定 30px，行间不留缝：10 条正好 300px（doc/51 §4 的预算）。 */
  gap: 0;
  /* 列表内不再出现滚动条（doc/50 §3）：高度由 10 条上限 + 折叠控制。 */
}
/* 项目 → 对话两层树（doc/50）：项目行整行可点，会话缩进并挂一条细竖线。 */
.tree {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-height: 0;
  flex: 1;
  overflow-y: auto;
}
.tree-group {
  display: flex;
  flex-direction: column;
  gap: 0.1rem;
}
/* 项目行 = 折叠按钮 + 「＋」新对话；外层用 flex 是为了不把 button 套进 button。 */
.tree-project-row {
  display: flex;
  align-items: center;
  gap: 0.1rem;
}
.tree-project {
  display: flex;
  align-items: center;
  gap: 0.35rem;
  flex: 1;
  min-width: 0;
  height: 34px;
  border: 0;
  background: transparent;
  border-radius: var(--radius-control);
  padding: 0 0.45rem;
  text-align: left;
}
.tree-project:hover {
  background: var(--hover);
}
/* 诊断页：当前正在诊断的项目行（点击其他行即切换诊断对象）。视觉语言对齐 .recent-item.on。 */
.tree-project.diagnosing {
  background: var(--bg-raised);
  box-shadow: inset 2px 0 0 var(--accent);
}
.tree-new {
  flex: none;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--muted);
  font-size: 0.95rem;
  line-height: 1;
}
.tree-new:hover {
  background: var(--hover);
  color: var(--accent-ink);
}
/* 展开/折叠两态各用一个文件夹图标：项目行与会话行字号接近，靠图标认层级。 */
.tree-folder {
  flex: none;
  width: 0.92rem;
  height: 0.92rem;
  color: var(--accent);
}
/* 右键挑的 emoji 图标（doc/50）：与文件夹占同一格，有图标时顶掉它。 */
.tree-icon {
  flex: none;
  width: 0.92rem;
  height: 0.92rem;
  font-size: 0.85rem;
  line-height: 0.92rem;
  text-align: center;
}
.tree-name {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--text-sm);
  font-weight: 500;
  color: var(--ink);
}
.tree-badge {
  flex: none;
  border: 1px solid var(--line);
  border-radius: 999px;
  padding: 0 0.3rem;
  font-size: 0.68rem;
  line-height: 1.35;
  color: var(--muted);
}
.tree-sessions {
  margin-left: 0.72rem;
  padding-left: 0.3rem;
  border-left: 1px solid var(--line);
}
.tree-empty {
  padding-left: 0.75rem;
  font-size: var(--text-xs);
}
/* 项目自己的「展示全部」（doc/50 §3）：缩进对齐到会话行文字。 */
.tree-more {
  align-self: flex-start;
  border: 0;
  background: transparent;
  margin-left: 1.02rem;
  padding: 0.05rem 0.45rem;
  font-size: var(--text-xs);
  color: var(--muted);
}
.tree-more:hover {
  color: var(--accent-ink);
}
/* 会话行单行（doc/51 §4）：标题左、时间右，行高 30px；标题与时间不再上下叠。 */
.recent-item {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
  height: 30px;
  border: 0;
  background: transparent;
  border-radius: var(--radius-control);
  padding: 0 0.45rem;
  text-align: left;
}
.recent-item:hover {
  background: var(--hover);
}
.recent-item.on {
  background: var(--accent-soft);
}
.recent-title {
  flex: 1;
  min-width: 0;
  font-size: var(--text-sm);
  color: var(--ink);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* 会话行右键挑的 emoji（doc/50）：没有时不占位（v-if），有才挤占标题宽度。 */
.recent-icon {
  flex: none;
  font-size: 0.82rem;
  line-height: 1;
}
.recent-time {
  flex: none;
  font-size: var(--text-xs);
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
/* 本 tab 里这场还在跑（doc/60 A5）：显性文字，不用小圆点。 */
.recent-run {
  flex: none;
  border-radius: 999px;
  background: var(--accent-soft);
  padding: 0 0.3rem;
  font-size: 0.68rem;
  line-height: 1.35;
  color: var(--accent-ink);
}
.recent-more {
  align-self: flex-start;
  border: 0;
  background: transparent;
  padding: 0.1rem 0.45rem;
  font-size: var(--text-xs);
  color: var(--muted);
}
.recent-more:hover {
  color: var(--accent-ink);
}

/* 叫停这一轮（doc/48 A3） */
.stop-btn {
  border: 1px solid var(--line-strong);
  background: #fff;
  border-radius: 999px;
  padding: 0.2rem 0.6rem;
  font-size: 0.75rem;
  color: var(--ink-soft);
}
.stop-btn:hover:not(:disabled) {
  border-color: #fecdd3;
  color: var(--danger);
}
.stop-btn:disabled {
  opacity: 0.55;
}
/* 叫停失败要看得见：此前 stopError 只写不读，点完没反应等于「没有停止能力」。 */
.hint.stop-fail { color: var(--danger); }
.ask-stop-fail { margin-left: auto; }
.logout {
  height: 28px;
  padding: 0 0.55rem;
}

.switcher {
  position: relative;
  flex: 1;
  min-width: 0;
}
.switcher-btn {
  display: flex;
  align-items: center;
  gap: 0.2rem;
  width: 100%;
  border: 0;
  background: transparent;
  color: inherit;
  text-align: left;
  padding: 0;
}
.switcher-btn .who { flex: 1; }
.chevron {
  width: 0.85rem;
  height: 0.85rem;
  flex: none;
  color: var(--muted);
}
.switcher-pop {
  position: absolute;
  z-index: 8;
  bottom: calc(100% + 0.45rem);
  left: 0;
  width: 16.5rem;
  max-height: 18rem;
  overflow: auto;
  background: var(--bg-raised);
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-panel);
  box-shadow: var(--shadow);
  padding: 0.35rem;
}
.switcher-row,
.switch-create {
  display: flex;
  align-items: baseline;
  gap: 0.4rem;
  width: 100%;
  border: 0;
  background: transparent;
  color: var(--ink);
  border-radius: var(--radius-control);
  padding: 0.45rem 0.55rem;
  text-align: left;
  font-size: 0.82rem;
}
.switcher-row strong {
  flex: 1;
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: 0.82rem;
}
.switcher-row .tag {
  flex: none;
  color: var(--muted);
  font-size: 0.72rem;
}
.switcher-row.on {
  background: var(--accent-soft);
}
.switcher-row:hover:not(:disabled),
.switch-create:hover {
  background: var(--hover);
}
.switcher-row:disabled { opacity: 0.6; }
.switch-create {
  border-top: 1px solid var(--line);
  border-radius: 0;
  margin-top: 0.25rem;
  color: var(--accent-ink);
}
.switch-create-form {
  display: flex;
  flex-direction: column;
  gap: 0.45rem;
  padding: 0.4rem 0.45rem 0.35rem;
}
.switch-create-form label {
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
  font-size: 0.75rem;
  color: var(--muted);
}
.switch-create-form input {
  height: 36px;
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-control);
  background: var(--bg-raised);
  color: var(--ink);
  padding: 0 0.55rem;
  font-size: var(--text-sm);
}
.switcher-pop .auth-error { margin: 0.3rem 0.4rem; }

.stage {
  position: relative;
  flex: 1;
  min-width: 0;
  /* **必须有 min-height: 0**：窄屏下 .app 变成 column 方向，flex item 的默认
     min-height:auto 会让它不肯收缩到内容以下 → .stage 被对话内容撑高 → body 溢出 →
     页面能滚（登录时聚焦密码框就把页面滚下半截，顶部的导航全被推出视口）。 */
  min-height: 0;
  display: flex;
  flex-direction: column;
}

.gate {
  margin: auto;
  width: min(100% - 2rem, 52rem);
  display: grid;
  grid-template-columns: 1.1fr 0.9fr;
  gap: 2.5rem;
  align-items: center;
}
.gate-copy h1 {
  margin: 0.8rem 0 0.45rem;
  font-size: 2.4rem;
  letter-spacing: 0.04em;
  font-weight: 650;
}
.gate-copy p {
  margin: 0;
  max-width: 28rem;
  color: var(--ink-soft);
  line-height: 1.7;
}
.gate-card {
  display: flex;
  flex-direction: column;
  gap: 0.8rem;
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius);
  padding: 1.35rem;
  box-shadow: var(--shadow);
}
.gate-card h2 {
  margin: 0;
  font-size: 1.15rem;
}
.gate-card label,
.secret {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  font-size: 0.8rem;
  color: var(--ink-soft);
}
.secret {
  position: relative;
}
.gate-card input {
  border: 1px solid var(--line-strong);
  background: #fff;
  border-radius: 12px;
  padding: 0.7rem 0.8rem;
  font-size: 0.95rem;
}
.gate-card .secret input { padding-right: 3.6rem; }
.gate-card input:focus {
  outline: none;
  border-color: #8fbfb0;
  box-shadow: 0 0 0 3px rgba(15, 110, 86, 0.14);
}
.ghost-link {
  position: absolute;
  right: 0.45rem;
  bottom: 0.45rem;
  border: 0;
  background: var(--bg);
  padding: 0.2rem 0.5rem;
}
.primary {
  margin-top: 0.3rem;
  border-radius: 999px;
  padding: 0.7rem 1rem;
  font-size: 0.95rem;
}
.primary:disabled {
  opacity: 0.55;
}
.auth-error,
.attach-notice {
  margin: 0;
  font-size: 0.8rem;
  line-height: 1.5;
  border-radius: 12px;
}
.auth-error {
  color: var(--danger);
  background: var(--danger-soft);
  padding: 0.55rem 0.7rem;
}
.auth-note {
  margin: 0;
  padding: 0.55rem 0.7rem;
  border-radius: 12px;
  font-size: 0.8rem;
  line-height: 1.5;
  color: var(--warn);
  background: var(--warn-soft);
}

/* 对话页外壳（doc/77）：对话区与右侧工作区横向并排。
   .stage 是纵向 flex，工作区不能直接挂在它下面，否则会掉到输入框下方。 */
.chat-wrap {
  flex: 1;
  min-width: 0;
  min-height: 0;
  display: flex;
}

.thread {
  /* 铺满对话区（doc/47 §5.5）：宽屏不再留 45rem 白边，左右各留 1.5rem 呼吸位。 */
  width: 100%;
  /* 下限 20rem：右侧 dock 再宽也不能把对话挤没——超支时收缩的是 dock（flex-shrink），不是对话。 */
  min-width: 20rem;
  margin: 0 auto;
  padding-left: 1.5rem;
  padding-right: 1.5rem;
  flex: 1;
  min-height: 0;
  display: flex;
  flex-direction: column;
  padding-bottom: 1rem;
}

/* 子代理档案条（doc/44 §2.4）：默认收起，只占一行；展开是列表，不挤压对话的滚动区。 */
.session-gone {
  margin: 0 0 8px;
  padding: 10px 14px;
  border: 1px solid #fed7aa;
  border-radius: 10px;
  background: var(--warn-soft, #fff7ed);
  color: var(--warn, #b45309);
}

.subagents {
  flex: none;
  padding: 0.85rem 0.2rem 0;
}
.subagent-bar {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  border: 1px solid var(--line);
  background: var(--bg-raised);
  border-radius: 999px;
  padding: 0.28rem 0.7rem;
  font-size: 0.78rem;
  color: var(--ink-soft);
}
.subagent-bar:hover {
  border-color: var(--line-strong);
}
.sub-toggle {
  margin-left: 0.2rem;
  color: var(--muted);
  font-size: 0.72rem;
}
.subagent-panel {
  margin-top: 0.4rem;
  max-height: 14rem;
  overflow: auto;
  border: 1px solid var(--line);
  background: var(--bg-raised);
  border-radius: 14px;
  padding: 0.4rem;
}
.subagent-panel ul {
  list-style: none;
  margin: 0;
  padding: 0;
}
.subagent-panel li {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  padding: 0.45rem 0.5rem;
  border-radius: 10px;
}
.subagent-panel li:hover {
  background: var(--bg);
}
.subagent-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 0.1rem;
}
.subagent-main strong {
  font-size: 0.82rem;
}
.subagent-id {
  color: var(--muted);
  font-size: 0.68rem;
  word-break: break-all;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
}
.subagent-time {
  color: var(--muted);
  font-size: 0.68rem;
}
.subagent-status {
  flex: none;
  border-radius: 999px;
  padding: 0.05rem 0.5rem;
  background: var(--bg);
  color: var(--muted);
  font-size: 0.72rem;
}
.subagent-status.complete {
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.subagent-status.interrupted {
  background: var(--warn-soft);
  color: var(--warn);
}
.subagent-go {
  flex: none;
  border: 1px solid var(--line-strong);
  background: #fff;
  border-radius: 999px;
  padding: 0.2rem 0.7rem;
  font-size: 0.76rem;
}
.subagent-go:hover {
  border-color: #b7d7cc;
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.subagent-note {
  display: flex;
  align-items: center;
  gap: 0.4rem;
  margin: 0.25rem 0;
  color: var(--muted);
  font-size: 0.78rem;
}
.subagent-note.error {
  color: var(--danger);
}
.subagent-retry {
  border: 0;
  background: transparent;
  color: inherit;
  padding: 0;
  font-size: 0.76rem;
  text-decoration: underline;
}
.list {
  flex: 1;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  padding: 1.4rem 0.2rem 1rem;
  scrollbar-width: thin;
  scrollbar-color: var(--line-strong) transparent;
}
.empty {
  margin: auto;
  max-width: 34rem;
  padding: 2rem 0 3rem;
}
.empty-kicker {
  margin: 0 0 0.4rem;
  color: var(--muted);
  font-size: var(--text-xs);
  font-weight: 600;
  letter-spacing: 0.1em;
  text-transform: uppercase;
}
.empty h2 {
  margin: 0;
  font-size: 20px;
  font-weight: 600;
  letter-spacing: -0.02em;
}
.empty-hint {
  margin: 0.55rem 0 1.2rem;
  color: var(--muted);
  font-size: var(--text-sm);
}
.starters {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}
.starters button {
  height: 32px;
  text-align: left;
  border: 1px solid var(--line);
  background: var(--bg-raised);
  border-radius: 999px;
  padding: 0 var(--space-3);
  color: var(--ink-soft);
  font-size: var(--text-sm);
}
.starters button:hover {
  border-color: var(--line-strong);
  background: var(--hover);
  color: var(--ink);
}

.older {
  align-self: center;
  gap: 0.4rem;
  font-size: var(--text-xs);
  color: var(--ink-soft);
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: 999px;
  padding: 0.25rem 0.75rem;
}
.older.muted {
  color: var(--muted);
  background: transparent;
  border-color: transparent;
}
button.older {
  font: inherit;
  cursor: pointer;
}
button.older:hover {
  color: var(--ink);
  border-color: var(--line);
}
.spinner {
  width: 0.75rem;
  height: 0.75rem;
  border-radius: 50%;
  border: 2px solid var(--line-strong);
  border-top-color: var(--accent);
  animation: spin 0.8s linear infinite;
}
@keyframes spin { to { transform: rotate(360deg); } }

/* 一轮 = 气泡 + 它带出的问答记录（方案卡是独立文档块，不塞进气泡里） */
.turn {
  width: 100%;
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}
.turn.user { align-items: flex-end; }
.turn.assistant { align-items: flex-start; }

.bubble {
  max-width: 86%;
  display: flex;
  align-items: flex-end;
  gap: 0.35rem;
  animation: rise 0.18s ease-out;
}
/* 铺宽后 assistant 正文用满列宽；用户消息保持窄气泡（右对齐的短句不该拉满）。 */
.bubble.assistant { max-width: 100%; }
.bubble.user { max-width: 78%; }
@keyframes rise {
  from { opacity: 0; transform: translateY(6px); }
  to { opacity: 1; transform: none; }
}
.bubble.user { flex-direction: row-reverse; }
.bubble.assistant .bubble-main { flex: 0 1 auto; }
.bubble-main {
  padding: var(--space-3) var(--space-4);
  line-height: 1.65;
  white-space: pre-wrap;
  word-break: break-word;
  /* flex 子项的自动最小宽度是内容宽度：长工具卡 / 宽表会把气泡顶出屏幕。
     允许收缩，溢出交给各自的滚动壳处理。 */
  min-width: 0;
}
.bubble p { margin: 0; }
.bubble.user .bubble-main {
  color: var(--ink);
  background: #e8eaed;
  border-radius: 18px;
}
.bubble.assistant .bubble-main {
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: 14px 14px 14px 4px;
}
.bubble.assistant.streaming .bubble-main {
  box-shadow: inset 2px 0 0 var(--accent);
}
.bubble.assistant.streaming .bubble-text::after {
  content: "";
  display: inline-block;
  width: 0.45rem;
  height: 1em;
  margin-left: 0.15rem;
  background: var(--accent);
  opacity: 0.7;
  vertical-align: text-bottom;
  animation: caret 1s steps(1) infinite;
}

/* 气泡容器自身（排版规则在全局 markdown.css 的 .md-body）。
   **v-html 注入的内容没有 scoped 的 data-v 属性** → 组件内要影响注入内容必须走 :deep()，
   否则一条都不生效（写普通后代选择器是最容易踩的坑）。 */
.bubble-text {
  margin: 0;
  min-width: 0;
  /* markdown 自带块结构；继承 .bubble-main 的 pre-wrap 会把 </p> 后面的换行
     也画成一行——每个气泡底部都多出一条空白。 */
  white-space: normal;
}
/* 气泡正文的 markdown 排版在全局 `markdown.css`（`.md-body`）：scoped 样式不跨组件，
   排版要被聊天气泡与两个文件视图共用，就必须抽成全局样式表 + 一个中性类名。
   气泡正文挂 `md-body`（模板里 `:class="MD_BODY_CLASS"`）。
   用户气泡现在是浅灰底（#e8eaed），与助手气泡同属浅底，直接继承同一套 markdown 样式，
   不再需要深底反色覆盖。 */
@keyframes caret {
  50% { opacity: 0; }
}
.bubble.queued { opacity: 0.72; }
.bubble.assistant.queued .bubble-main { border-style: dashed; }
.bubble.error .bubble-main {
  background: var(--danger-soft);
  border-color: #fecdd3;
  color: var(--danger);
  box-shadow: none;
}
/* 中断（可续）不是失败：用琥珀色，跟 error 的红、正常态的白都区分开。
   页面上一眼看得出「这场还能接」，而不是「这场炸了」。 */
.bubble.interrupted .bubble-main {
  background: var(--warn-soft);
  border-color: #fed7aa;
  color: var(--warn);
  box-shadow: none;
}
/* 「继续这一轮」：只出现在中断且还能续的气泡上。 */
.resume-btn {
  display: inline-block;
  margin-top: 0.45rem;
  padding: 0.3rem 0.9rem;
  border: 1px solid var(--warn);
  border-radius: 999px;
  background: transparent;
  color: var(--warn);
  font-size: 0.8rem;
  line-height: 1.4;
  cursor: pointer;
}
.resume-btn:hover { background: #fff; }
.resume-btn:focus-visible {
  outline: none;
  border-color: var(--warn);
  box-shadow: 0 0 0 3px rgba(154, 52, 18, 0.14);
}
/* Flow 结果文件引用（doc/89）：改动文件行同款排法——整行可点，标题 + 逻辑路径，
   点击在右侧文件标签打开 md 预览。 */
.file-ref {
  display: inline-flex;
  align-items: center;
  gap: var(--space-2);
  margin: 2px 0 0;
  padding: 6px 10px;
  border: 1px solid var(--tako-border, #d8dee6);
  border-radius: 8px;
  background: var(--bg, #fff);
  cursor: pointer;
  text-align: left;
  max-width: 100%;
}
.file-ref:hover { background: var(--hover, rgba(0, 0, 0, 0.05)); }
.file-ref-icon { flex: none; font-size: 15px; }
.file-ref-text { display: flex; flex-direction: column; min-width: 0; }
.file-ref-title { font-weight: 600; font-size: 13px; }
.file-ref-path {
  font-size: 12px;
  color: var(--tako-muted, #888);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
/* 用量与复制：气泡下方一行，12px --muted，gap 8px（doc/51 §6）。 */
.bubble-meta {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 0 var(--space-2);
}
.bubble-meta.user { justify-content: flex-end; }
.bubble-meta.assistant { justify-content: flex-start; }
.copy {
  display: block;
  width: fit-content;
  margin: 0;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--muted);
  font-size: var(--text-xs);
}
.copy:hover { color: var(--ink); }

.typing {
  display: inline-flex;
  gap: 0.28rem;
  height: 1.2em;
  align-items: center;
}
.typing i {
  width: 0.36rem;
  height: 0.36rem;
  border-radius: 50%;
  background: var(--muted);
  animation: blink 1.2s ease-in-out infinite;
}
.typing i:nth-child(2) { animation-delay: 0.15s; }
.typing i:nth-child(3) { animation-delay: 0.3s; }
@keyframes blink {
  0%, 60%, 100% { opacity: 0.3; transform: translateY(0); }
  30% { opacity: 1; transform: translateY(-2px); }
}
/* 状态行（A1）：跟在三个点后面，说明这一拍在等什么、等了多久。
   tabular-nums 让秒数变化时后面的字不跟着左右抖。 */
.run-status {
  display: inline-flex;
  align-items: center;
  margin-left: 0.4rem;
  color: var(--muted);
  font-size: var(--text-xs);
  font-variant-numeric: tabular-nums;
}
.note {
  gap: 0.3rem;
  margin-top: 0.4rem !important;
  font-size: var(--text-xs);
  color: var(--muted);
}
.bubble.error .note { color: var(--danger); }
.bubble.interrupted .note { color: var(--warn); }
.bubble-file {
  gap: 0.4rem;
  flex-wrap: wrap;
  font-size: 0.82rem;
}
.bubble-file svg {
  width: 0.95rem;
  height: 0.95rem;
  flex: none;
}
.media-btn {
  display: block;
  padding: 0;
  border: 0;
  background: transparent;
  margin-bottom: 0.4rem;
}
.bubble-media {
  display: block;
  max-width: min(100%, 20rem);
  max-height: 18rem;
  border-radius: 0.7rem;
  background: #fff;
}
.usage {
  display: inline;
  margin: 0;
  font-size: var(--text-xs);
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.usage.warm { color: var(--warn); }
.usage.hot { color: var(--danger); }

.attach-notice {
  color: var(--warn);
  background: var(--warn-soft);
  border: 1px solid #fed7aa;
  padding: 0.45rem 0.7rem;
}
.drop-hint {
  position: absolute;
  inset: 0.75rem;
  z-index: 20;
  display: grid;
  place-items: center;
  color: var(--accent-ink);
  background: rgba(229, 243, 238, 0.92);
  border: 1.5px dashed #7dbaa8;
  border-radius: 22px;
  pointer-events: none;
  font-size: 1rem;
}
.flow-waiting-row {
  display: flex;
  flex: 0 0 auto;
  flex-direction: column;
  gap: 0.5rem;
}
.composer {
  display: flex;
  flex: 0 0 auto;
  flex-direction: column;
  gap: 0.35rem;
  position: relative;
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-panel);
  padding: var(--space-3);
  box-shadow: var(--shadow);
}
/* 高度拖动条（composer-resize）：20px 透明热区包着 5px 的白色短条——
   6px 的线鼠标按不住。短条悬停变深，提示这里可以拖。 */
.composer-grip {
  position: absolute;
  top: -10px;
  left: 50%;
  transform: translateX(-50%);
  width: 88px;
  height: 20px;
  display: flex;
  align-items: center;
  justify-content: center;
  cursor: ns-resize;
  touch-action: none;
  z-index: 2;
}
.composer-grip::before {
  content: '';
  width: 56px;
  height: 5px;
  border-radius: 999px;
  background: var(--bg-raised);
  border: 1px solid var(--line);
}
.composer-grip:hover::before { background: var(--hover); border-color: var(--muted); }
.composer:focus-within {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft), var(--shadow);
}
.composer textarea {
  width: 100%;
  resize: none;
  border: 0;
  outline: none;
  background: transparent;
  padding: 0.15rem var(--space-1) 0;
  line-height: 1.55;
  /* 默认 3 行基线（doc/85 §12.2）：写目标时一眼能看全。拖动条设的 inline minHeight 会覆盖它。 */
  min-height: 4.8rem;
}
.composer textarea::placeholder { color: var(--muted); }
/* 斜杠菜单（doc/85 §12.2）：浮在输入框上方，不占布局高度。 */
.slash-menu {
  position: absolute;
  left: 0;
  right: 0;
  bottom: calc(100% + 6px);
  z-index: 6;
  display: flex;
  flex-direction: column;
  gap: 0.15rem;
  padding: 0.3rem;
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-panel);
  box-shadow: var(--shadow);
}
.slash-item {
  display: flex;
  flex-direction: column;
  gap: 0.1rem;
  width: 100%;
  text-align: left;
  border: 0;
  border-radius: 8px;
  background: none;
  color: inherit;
  font: inherit;
  padding: 0.4rem 0.55rem;
  cursor: pointer;
}
.slash-item.on { background: var(--accent-soft); }
.slash-label { font-size: var(--text-sm); font-weight: 600; }
.slash-desc { font-size: var(--text-xs); color: var(--muted); }
.slash-hint {
  margin: 0;
  padding: 0.2rem 0.55rem 0.1rem;
  font-size: 0.68rem;
  color: var(--muted);
}
.chips {
  display: flex;
  flex-wrap: wrap;
  gap: 0.35rem;
  padding: 0 0.2rem;
}
.chip {
  gap: 0.35rem;
  max-width: 16rem;
  background: var(--bg);
  border: 1px solid var(--line);
  border-radius: 999px;
  padding: 0.15rem 0.35rem 0.15rem 0.15rem;
  font-size: 0.75rem;
}
.chip img {
  width: 1.45rem;
  height: 1.45rem;
  object-fit: cover;
  border-radius: 999px;
}
.chip-x {
  border: 0;
  background: transparent;
  color: var(--muted);
  padding: 0 0.25rem;
  font-size: 0.95rem;
  line-height: 1;
}
.chip-x:hover { color: var(--danger); }
.composer-bar { gap: var(--space-2); padding-left: 0.1rem; }
.net-mode { position: relative; }
.net-mode-chip {
  display: inline-flex;
  align-items: center;
  gap: 0.3rem;
  border: 1px solid var(--line);
  background: var(--bg-raised);
  color: var(--ink);
  border-radius: 999px;
  padding: 0.25rem 0.6rem;
  font-size: var(--text-xs);
  cursor: pointer;
}
.net-mode-chip:hover { border-color: var(--muted); }
.net-mode-chip-icon { font-size: 0.85rem; line-height: 1; }
.net-mode-chip-chev { width: 0.7rem; height: 0.7rem; color: var(--muted); }
.net-mode-menu {
  /* chip 上方的小浮层（2026-11-28 参考图定的形态）：白卡 + 阴影 + 圆角，
     锚在 chip 正上方（bottom: calc(100% + 6px)），不接管输入框。
     行是三栏：图标 | 标题/描述 | 当前项打勾。 */
  position: absolute;
  bottom: calc(100% + 6px);
  left: 0;
  min-width: 15rem;
  z-index: 6;
  display: grid;
  gap: 0.1rem;
  padding: 0.3rem;
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: 12px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.12);
}
.net-mode-item {
  display: grid;
  grid-template-columns: auto 1fr auto;
  align-items: center;
  gap: 0.55rem;
  text-align: left;
  padding: 0.5rem 0.55rem;
  border: 0;
  border-radius: 8px;
  background: transparent;
  cursor: pointer;
  color: inherit;
}
.net-mode-item:hover { background: var(--hover); }
.net-mode-item.on { background: var(--accent-soft); }
.net-mode-item-icon { font-size: 1.05rem; line-height: 1; }
.net-mode-item-text { display: grid; gap: 0.1rem; min-width: 0; }
.net-mode-check { width: 0.95rem; height: 0.95rem; color: var(--accent-ink); }
.net-mode-label { font-size: var(--text-sm); font-weight: 600; }
.net-mode-desc { font-size: var(--text-xs); color: var(--muted); }
.net-approval-stack {
  display: grid;
  gap: 0.5rem;
  margin: 0 0 0.55rem;
}
.net-approval-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 0.75rem;
  padding: 0.65rem 0.8rem;
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--bg-raised);
}
.net-approval-body { display: grid; gap: 0.15rem; font-size: var(--text-sm); }
.net-approval-body b { font-size: var(--text-sm); }
.net-approval-policy { color: var(--muted); font-size: var(--text-xs); }
.net-approval-actions { display: flex; gap: 0.4rem; flex-shrink: 0; }
.net-allow, .net-deny {
  border: 1px solid var(--line);
  border-radius: 8px;
  padding: 0.35rem 0.7rem;
  font-size: var(--text-xs);
  cursor: pointer;
  background: var(--bg-raised);
}
.net-allow { background: var(--accent-soft); border-color: transparent; }
.net-deny { color: var(--danger); }
.net-approval-error { margin: 0; color: var(--danger); font-size: var(--text-xs); }
/* 空对话的落点选择（doc/60 A3b）：跟发送按钮同一行，选中即写当前实例的落点。 */
.landing-pick {
  display: inline-flex;
  align-items: center;
  gap: 0.25rem;
  flex: none;
  font-size: var(--text-xs);
  color: var(--muted);
}
.landing-pick select {
  max-width: 9rem;
  height: 26px;
  border: 1px solid var(--line);
  border-radius: var(--radius-control);
  background: var(--bg-raised);
  color: var(--ink);
  font-size: var(--text-xs);
  padding: 0 0.3rem;
}
.icon-btn,
.send {
  width: 32px;
  height: 32px;
  display: grid;
  place-items: center;
  flex: none;
  padding: 0;
}
.icon-btn { border-radius: 50%; }
.icon-btn svg,
.send svg { width: 1.05rem; height: 1.05rem; }
.icon-btn:disabled { opacity: 0.4; }
.hint {
  margin-right: auto;
  min-width: 0;
}
.hint.live { color: var(--accent-ink); }
.hint.queue { color: var(--warn); }
.send { border-radius: 50%; }
.send:disabled {
  background: var(--hover);
  color: var(--muted);
}

.jump {
  position: absolute;
  left: 50%;
  bottom: 8.2rem;
  transform: translateX(-50%);
  padding: 0.35rem 0.75rem;
  background: var(--bg-raised);
  box-shadow: var(--shadow);
}

.lightbox {
  position: fixed;
  inset: 0;
  z-index: 40;
  display: grid;
  /* safe center：放大到超出视口时可滚动，且滚动范围从图片左上角开始（普通 center 会切掉顶边）。 */
  place-items: safe center;
  overflow: auto;
  padding: 2rem;
  background: rgba(28, 25, 23, 0.78);
}
.lightbox img {
  max-width: min(92vw, 64rem);
  max-height: 88vh;
  border-radius: 14px;
  cursor: zoom-in;
}
.lightbox img.zoomed {
  max-width: none;
  max-height: none;
  border-radius: 8px;
  cursor: zoom-out;
}
.lightbox-close {
  position: fixed;
  top: 1rem;
  right: 1rem;
  width: 2.2rem;
  height: 2.2rem;
  border: 0;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.16);
  color: #fff;
  font-size: 1.3rem;
  line-height: 1;
}
.lightbox-close:hover {
  background: rgba(255, 255, 255, 0.28);
}

@media (max-width: 860px) {
  .app { flex-direction: column; }
  /* Flow 卡列表（doc/85）：窄屏不再与对话抢一行——对话占满高，卡片条落在输入框下方。 */
  .chat-wrap { flex-direction: column; }
  /* 顶栏（doc/51 §5）：≤860px 只留品牌 / 新对话 / 菜单，树与账户进抽屉。
     doc/48 的五格顶栏在型号小的手机上会把聊天挤到 120px 高。 */
  .rail {
    display: flex;
    align-items: center;
    gap: var(--space-2);
    width: auto;
    height: 52px;
    flex: none;
    padding: 0 var(--space-3);
    border-right: 0;
    border-bottom: 1px solid var(--line);
    position: relative;
    z-index: 30;
  }
  .brand { padding: 0; }
  .brand-sub { display: none; }
  /* 移动端侧栏是抽屉（menu-btn 开合），不需要再叠一个收起按钮。 */
  .rail-fold { display: none; }
  .new-wrap { position: static; margin-left: auto; }
  .new-chat { height: 32px; padding: 0 var(--space-3); }
  .menu-btn {
    display: grid;
    place-items: center;
    width: 32px;
    height: 32px;
    border: 1px solid var(--line-strong);
    border-radius: var(--radius-control);
    background: var(--bg-raised);
    color: var(--ink);
  }
  .menu-btn:hover { background: var(--hover); }
  .menu-btn svg { width: 1rem; height: 1rem; }

  /* 抽屉 = 同一份 DOM 换个定位（doc/51 §5）：宽度固定，背后加遮罩。 */
  .rail-body { display: none; }
  .rail.drawer-open .rail-body {
    display: flex;
    flex-direction: column;
    gap: var(--space-3);
    position: fixed;
    inset: 0 auto 0 0;
    z-index: 40;
    width: 280px;
    max-width: calc(100vw - 3rem);
    padding: var(--space-4) var(--space-3);
    padding-bottom: calc(var(--space-3) + env(safe-area-inset-bottom));
    background: var(--sidebar);
    border-right: 1px solid var(--line);
    box-shadow: var(--shadow);
  }
  .rail.drawer-open .recent { flex: 1; }
  .drawer-backdrop {
    display: block;
    position: fixed;
    inset: 0;
    z-index: 35;
    background: rgba(16, 17, 20, 0.45);
  }
  .rail-foot { padding: 0.55rem 0.2rem 0; border-top: 1px solid var(--line); }
  .who { max-width: none; }
  .switcher-pop {
    bottom: auto;
    top: calc(100% + 0.35rem);
    left: auto;
    right: 0;
    width: min(16.5rem, calc(100vw - 1.4rem));
  }
  .pop {
    top: calc(100% + 0.35rem);
    left: 0.7rem;
    width: min(16rem, calc(100vw - 1.4rem));
  }
  .gate {
    grid-template-columns: 1fr;
    gap: 1.2rem;
    width: min(100% - 1.5rem, 28rem);
  }
  .gate-copy h1 { font-size: 1.8rem; }
  .thread {
    width: 100%;
    min-width: 0;
    padding-left: 0.6rem;
    padding-right: 0.6rem;
    padding-bottom: calc(0.75rem + env(safe-area-inset-bottom));
  }
  /* 只藏键盘操作提示；停止失败是 alert，不能跟着藏（否则手机上点了停止没反应也没字）。 */
  .hint:not(.live):not(.queue):not(.stop-fail) { display: none; }

  /* 触屏尺寸（doc/51 §5 续）：鼠标 32px 够用，手指不够——输入框 16px 以下
     iOS 还会在聚焦时自动放大整页。这里只放大控件，不改排版。 */
  .composer textarea,
  .ask-other textarea,
  .gate-card input {
    font-size: 16px;
  }
  .icon-btn,
  .send {
    width: 36px;
    height: 36px;
  }
  .new-chat { height: 36px; }
  .menu-btn {
    width: 36px;
    height: 36px;
  }
  .recent-item { height: 40px; }
  .stop-btn {
    padding: 0.32rem 0.7rem;
    font-size: 0.78rem;
  }
  .ask-option { min-height: 44px; }
  /* 列表滚到头不要触发浏览器的下拉刷新 / 回弹链。 */
  .list { overscroll-behavior: contain; }
}

/* 窄屏（手机，doc/48 D4）：全站原来只有 860px 一个断点，375px 上侧边栏挤成一团。
   这里只做「压缩」不做「图标化」——四个没有文字的图标反而更难认。 */
@media (max-width: 480px) {
  .rail {
    padding: 0 var(--space-2);
    gap: var(--space-1);
  }
  .new-chat { padding: 0 var(--space-2); white-space: nowrap; }
  .logout { padding: 0.2rem 0.4rem; font-size: 0.72rem; }
  .recent-time { display: none; }
  .composer { padding: var(--space-2) var(--space-3); }
  .gate-card { padding: 0.9rem 0.85rem 1rem; }
  /* 手机没有硬件键盘，`Enter 提交 · Shift+Enter 换行` 只会把 footer 挤成两行；
     留按钮、把提示藏掉，按钮靠右。 */
  .ask-hint { display: none; }
  .ask-foot { justify-content: flex-end; }
  .ask-dock { padding: 0.7rem 0.75rem 0.65rem; }
}

/* 工具卡（doc/59）：一行一句「调了什么」，展开看参数与回执原文 */
.tool-cards {
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
  margin-top: 0.55rem;
  min-width: 0;
}
/* 卡片排在正文上方时（那次调用先发生），间距换到另一边 */
.tool-cards:first-child { margin-top: 0; }
.tool-cards + .bubble-text { margin-top: 0.55rem; }
/* 思考区块（19v6-01 §2 的 kind=reasoning 帧）：气泡顶部的可折叠区，muted 小字、限高可滚。
   收口后气泡由 runlog 重建、无 reasoning 字段，整块自然消失。 */
.reasoning {
  margin: 0 0 0.55rem;
  border: 1px dashed var(--line);
  border-radius: 10px;
  background: var(--bg);
  font-size: var(--text-sm);
  color: var(--ink-soft);
}
.reasoning summary {
  cursor: pointer;
  padding: 0.3rem 0.55rem;
  color: var(--ink-soft);
}
.reasoning summary::-webkit-details-marker { display: none; }
.reasoning-body {
  max-height: 14rem;
  overflow: auto;
  padding: 0 0.55rem 0.45rem;
  white-space: pre-wrap;
  word-break: break-word;
  line-height: 1.55;
}
.tool-card {
  border: 1px solid var(--line);
  border-radius: 10px;
  background: var(--bg);
  padding: 0.15rem 0.55rem;
  font-size: 0.8rem;
}
.tool-card[data-state='failed'] { border-color: var(--danger-soft); }
.tool-card summary {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  cursor: pointer;
  list-style: none;
  padding: 0.3rem 0;
  color: var(--ink-soft);
}
.tool-card summary::-webkit-details-marker { display: none; }
.tool-name { flex: 1 1 0; font-weight: 550; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.tool-agent {
  flex: none;
  border-radius: 999px;
  padding: 0 0.4rem;
  background: var(--hover);
  color: var(--muted);
  font-size: 0.66rem;
}
.tool-chip {
  flex: none;
  margin-left: auto;
  border-radius: 999px;
  padding: 0 0.45rem;
  background: var(--hover);
  color: var(--muted);
  font-size: 0.68rem;
}
.tool-chip.fail { background: var(--danger-soft); color: var(--danger); }
.tool-fail {
  margin: 0 0 0.35rem;
  color: var(--danger);
  font-size: 0.76rem;
  line-height: 1.5;
  white-space: pre-wrap;
  word-break: break-word;
}
.tool-args {
  margin: 0 0 0.35rem;
  padding: 0.4rem 0.55rem;
  border-radius: 8px;
  border: 1px dashed var(--line);
  background: var(--bg-raised);
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 0.7rem;
  line-height: 1.5;
  color: var(--muted);
  white-space: pre-wrap;
  word-break: break-word;
}
.tool-out {
  margin: 0 0 0.5rem;
  padding: 0.5rem 0.6rem;
  border-radius: 8px;
  background: var(--bg-raised);
  border: 1px solid var(--line);
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 0.72rem;
  line-height: 1.55;
  white-space: pre-wrap;
  word-break: break-word;
}
.tool-wait { margin: 0 0 0.4rem; color: var(--muted); font-size: 0.74rem; }

/* 问答记录（doc/47 §5.2）：气泡下方留档，方案按文档块渲染 */
.qa-stack {
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
}
.qa-card {
  border: 1px solid var(--line-strong);
  border-radius: 16px;
  background: var(--bg-raised);
  padding: 0.72rem 0.9rem;
  box-shadow: 0 1px 2px rgba(68, 48, 24, 0.04);
}
.qa-card.plan {
  border-color: #bcd6c7;
  background: #f7fbf8;
}
/* 安装确认（doc/52 D24）：与方案卡同一种「程序卡片」，换一套冷色区分授权类动作。 */
.qa-card.install {
  border-color: #c7d4e6;
  background: #f7fafd;
}
.qa-card.stale { opacity: 0.66; }
.qa-head {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  margin-bottom: 0.45rem;
}
.qa-kind {
  font-size: 0.7rem;
  font-weight: 650;
  letter-spacing: 0.1em;
  text-transform: uppercase;
  color: var(--muted);
}
.qa-card.plan .qa-kind { color: #2f7d5b; }
.qa-card.install .qa-kind { color: #2f5d8a; }
.qa-chip {
  font-size: 0.7rem;
  line-height: 1.5;
  border-radius: 999px;
  padding: 0.02rem 0.5rem;
  background: var(--bg);
  color: var(--muted);
}
.qa-chip.pending {
  background: #fff4de;
  color: #a05a00;
}
.qa-chip.answered.approve,
.qa-chip.answered:not(.revise) {
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.qa-chip.answered.revise {
  background: var(--warn-soft);
  color: var(--warn);
}
.qa-question {
  margin: 0;
  font-size: 0.9rem;
  line-height: 1.6;
  white-space: pre-wrap;
}
.qa-opts {
  list-style: none;
  margin: 0.5rem 0 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.25rem;
}
.qa-opts li {
  display: flex;
  gap: 0.5rem;
  align-items: baseline;
  padding: 0.28rem 0.5rem;
  border-radius: 8px;
  background: var(--bg);
  font-size: 0.84rem;
  line-height: 1.55;
}
.qa-opts li.picked {
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.qa-num {
  flex: none;
  min-width: 1.1rem;
  color: var(--muted);
  font-size: 0.74rem;
  font-variant-numeric: tabular-nums;
}
.qa-answer {
  margin: 0.55rem 0 0;
  font-size: 0.8rem;
  line-height: 1.55;
  color: var(--ink-soft);
  white-space: pre-wrap;
}
/* 提问的答案独立成用户气泡（doc/47 §5.5）：右对齐、宽度与普通用户消息一致。 */
.qa-answer-bubble {
  align-self: flex-end;
  max-width: 78%;
  display: flex;
}
.qa-answer-bubble .bubble { max-width: 100%; }
.qa-answer-bubble .bubble-main { white-space: pre-wrap; word-break: break-word; }
.qa-note {
  margin: 0.4rem 0 0;
  font-size: 0.78rem;
  color: var(--muted);
}
.qa-note.error { color: var(--danger); }

/* 看板（doc/41 §5.2 / kimi TodoPanel）：桌面端由右侧 Todo 标签承担（doc/78），
   输入框上方这条只在 ≤860px 显示（那里没有工作区），模板与折叠逻辑原样保留。 */
.todo-dock {
  display: none;
  flex: none;
  margin: 0 0 0.5rem;
  border: 1px solid var(--line);
  border-radius: 14px;
  background: rgba(255, 253, 248, 0.9);
  padding: 0.3rem 0.45rem;
}
@media (max-width: 860px) {
  .todo-dock { display: block; }
}
.todo-head {
  display: flex;
  align-items: center;
  gap: 0.5rem;
  width: 100%;
  border: 0;
  background: transparent;
  color: var(--ink-soft);
  padding: 0.25rem 0.3rem;
  text-align: left;
}
.todo-title {
  font-size: 0.76rem;
  font-weight: 650;
  letter-spacing: 0.06em;
}
.todo-count {
  flex: none;
  font-size: 0.72rem;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.todo-meter {
  flex: 1;
  height: 4px;
  border-radius: 999px;
  background: var(--bg);
  overflow: hidden;
}
.todo-meter i {
  display: block;
  height: 100%;
  background: var(--accent);
  transition: width 0.3s ease;
}
.todo-chev {
  flex: none;
  font-size: 0.7rem;
  color: var(--muted);
}
.todo-dock ul {
  list-style: none;
  margin: 0.1rem 0 0.1rem;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.05rem;
}
.todo-row {
  display: flex;
  align-items: baseline;
  gap: 0.45rem;
  padding: 0.22rem 0.35rem;
  border-radius: 8px;
  font-size: 0.82rem;
  line-height: 1.5;
}
.todo-row.in_progress { background: var(--accent-soft); }
.todo-icon {
  flex: none;
  width: 0.9rem;
  text-align: center;
  font-size: 0.74rem;
  color: var(--muted);
}
.todo-row.completed .todo-icon,
.todo-row.in_progress .todo-icon { color: var(--accent-ink); }
.todo-subject {
  flex: 1;
  min-width: 0;
}
.todo-row.completed .todo-subject {
  color: var(--muted);
  text-decoration: line-through;
}
.todo-status {
  flex: none;
  font-size: 0.68rem;
  color: var(--muted);
}
.todo-more { padding: 0 0.35rem; }
.todo-more button {
  border: 0;
  background: transparent;
  color: var(--accent-ink);
  font-size: 0.74rem;
  padding: 0.15rem 0;
}

/* 等人面板（doc/47 §5.2）：问题卡与方案卡共用外壳，plan 修饰类换色 */
.ask-dock {
  flex: none;
  display: flex;
  flex-direction: column;
  gap: 0.55rem;
  outline: none;
  border: 1px solid #cdbfa0;
  border-radius: 20px;
  background: linear-gradient(180deg, #fffdf7, #fbf8f0);
  padding: 0.85rem 0.95rem 0.75rem;
  box-shadow: var(--shadow);
}
.ask-dock:focus-visible,
.ask-dock:focus {
  border-color: #b7a67f;
  box-shadow: 0 0 0 4px rgba(154, 138, 99, 0.12), var(--shadow);
}
.ask-dock.plan {
  border-color: #bcd6c7;
  background: linear-gradient(180deg, #fbfefc, #f4faf6);
}
.ask-dock.plan:focus-visible,
.ask-dock.plan:focus {
  border-color: #8fbfac;
  box-shadow: 0 0 0 4px rgba(15, 110, 86, 0.1), var(--shadow);
}
.ask-dock.install {
  border-color: #c7d4e6;
  background: linear-gradient(180deg, #fbfdff, #f4f8fd);
}
.ask-dock.install:focus-visible,
.ask-dock.install:focus {
  border-color: #9fb8d6;
  box-shadow: 0 0 0 4px rgba(47, 93, 138, 0.1), var(--shadow);
}
.ask-dock-head {
  display: flex;
  align-items: center;
  gap: 0.5rem;
}
.ask-kicker {
  font-size: 0.72rem;
  font-weight: 650;
  letter-spacing: 0.1em;
  text-transform: uppercase;
  color: #9a7b2e;
}
.ask-dock.plan .ask-kicker { color: #2f7d5b; }
.ask-dock.install .ask-kicker { color: #2f5d8a; }
.ask-nav {
  margin-left: auto;
  display: flex;
  align-items: center;
  gap: 0.2rem;
  font-size: 0.72rem;
  color: var(--muted);
  font-variant-numeric: tabular-nums;
}
.ask-nav button {
  border: 0;
  background: transparent;
  color: var(--ink-soft);
  font-size: 0.95rem;
  line-height: 1;
  padding: 0 0.2rem;
}
.ask-nav button:disabled { opacity: 0.28; }
.ask-stop { margin-left: auto; }
.ask-question {
  margin: 0;
  font-size: 0.95rem;
  line-height: 1.62;
  white-space: pre-wrap;
}
.ask-options {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
}
.ask-option {
  display: flex;
  align-items: center;
  gap: 0.55rem;
  width: 100%;
  border: 1px solid var(--line);
  border-radius: 12px;
  background: #fff;
  padding: 0.5rem 0.65rem;
  text-align: left;
  font-size: 0.88rem;
  line-height: 1.5;
  color: var(--ink);
}
.ask-option:hover { border-color: #c3b18a; }
.ask-option.on {
  border-color: var(--accent);
  background: var(--accent-soft);
  color: var(--accent-ink);
}
.ask-opt-text {
  flex: 1;
  min-width: 0;
}
.ask-check {
  flex: none;
  width: 0.9rem;
  text-align: center;
  color: var(--accent-ink);
}
.ask-other {
  display: flex;
  gap: 0.5rem;
  align-items: flex-start;
  border: 1px solid var(--line);
  border-radius: 12px;
  background: #fff;
  padding: 0.45rem 0.55rem;
}
.ask-other.on {
  border-color: var(--accent);
  box-shadow: 0 0 0 3px rgba(15, 110, 86, 0.08);
}
.ask-other .qa-num { padding-top: 0.22rem; }
.ask-other textarea {
  flex: 1;
  min-width: 0;
  border: 0;
  outline: none;
  background: transparent;
  color: inherit;
  font: inherit;
  font-size: 0.88rem;
  line-height: 1.55;
  padding: 0.1rem 0;
  resize: none;
}
.ask-textarea {
  width: 100%;
  box-sizing: border-box;
  border: 1px solid var(--line-strong);
  border-radius: 12px;
  background: #fff;
  color: var(--ink);
  font: inherit;
  font-size: 0.86rem;
  line-height: 1.6;
  padding: 0.6rem 0.7rem;
  resize: vertical;
}
.ask-textarea:focus {
  outline: none;
  border-color: #8fbfb0;
  box-shadow: 0 0 0 3px rgba(15, 110, 86, 0.1);
}
.ask-lede {
  margin: 0;
  font-size: 0.8rem;
  line-height: 1.55;
  color: var(--ink-soft);
}
.ask-foot {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  flex-wrap: wrap;
}
.ask-hint {
  flex: 1;
  min-width: 7rem;
  font-size: 0.72rem;
  color: var(--muted);
}
.ask-btn {
  border: 1px solid var(--line-strong);
  border-radius: 999px;
  background: #fff;
  color: var(--ink-soft);
  font-size: 0.82rem;
  line-height: 1.4;
  padding: 0.42rem 0.9rem;
}
.ask-btn:hover:not(:disabled) {
  border-color: #c3b18a;
  color: var(--ink);
}
.ask-btn.ghost { background: transparent; }
.ask-btn.primary {
  background: var(--ink);
  border-color: var(--ink);
  color: #f6f1e7;
}
.ask-btn.primary:hover:not(:disabled) {
  background: #292524;
  color: #f6f1e7;
}
.ask-btn.primary:disabled {
  opacity: 0.42;
}
.ask-btn.danger {
  background: #fff8f2;
  border-color: #e7c3a8;
  color: #9a3412;
}
.ask-btn.danger:hover:not(:disabled) {
  background: #fff;
  border-color: var(--warn);
  color: var(--warn);
}
.ask-error {
  margin: 0;
  flex: 1;
  min-width: 7rem;
  font-size: 0.78rem;
  color: var(--danger);
}
</style>
