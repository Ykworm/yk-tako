<script setup lang="ts">
// FlowView.vue — doc/92 v2 详情：执行、调用、资源、错误、恢复链与结果。
// SSE/BroadcastChannel 只触发失效重拉；活跃 Flow 与待发布结果由轮询兜底。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  abandonFlow,
  getFlow,
  getFlowHistory,
  republishFlow,
  stopFlow,
  type FlowCall,
  type FlowDetail,
  type FlowEvent,
  type FlowExecution,
  type FlowResource,
  type FlowStatus,
} from './flowApi'
import { onEventStreamOpen, onMutation } from './mutation'
import { ApiError } from './api'

const props = defineProps<{ flowId: string; canWrite: boolean }>()
const emit = defineEmits<{
  (e: 'open-file', path: string): void
  (e: 'open-flow', flowId: string): void
  (e: 'goto-recovery', flowId: string, sessionId: string): void
  (e: 'open-task', taskId: string): void
  (e: 'new-flow', goal: string, sessionId: string): void
}>()

type Tab = 'history' | 'executions' | 'calls' | 'resources' | 'errors' | 'recovery' | 'result'
const detail = ref<FlowDetail | null>(null)
const events = ref<FlowEvent[]>([])
const nextCursor = ref('')
const error = ref('')
const busy = ref(false)
const republishing = ref(false)
const loadingHistory = ref(false)
const tab = ref<Tab>('calls')
let timer: ReturnType<typeof setInterval> | null = null
let stopMutation: (() => void) | null = null
let stopStreamOpen: (() => void) | null = null
let copyTimer: ReturnType<typeof setTimeout> | null = null
let requestVersion = 0

const status = computed<FlowStatus | ''>(() => detail.value?.status ?? '')
const terminal = computed(() => ['handed_off', 'succeeded', 'stopped'].includes(status.value))
const needsPolling = computed(() => {
  if (!detail.value) return true
  if (!terminal.value) return true
  return detail.value.status === 'succeeded' &&
    ['pending', 'publishing'].includes(detail.value.resultPublishStatus)
})

const allowedTabs = computed<Tab[]>(() => {
  switch (status.value) {
    case 'stopped':
      return ['history']
    case 'handed_off':
      return ['history', 'recovery']
    case 'succeeded':
      return ['history', 'executions', 'calls', 'resources', 'errors', 'result']
    default:
      return ['history', 'executions', 'calls', 'resources', 'errors', 'recovery']
  }
})

watch(allowedTabs, (tabs) => {
  if (!tabs.includes(tab.value)) tab.value = tabs[0]
})

// waiting_user 优先落到「恢复与接手」，避免用户只看见调用列表、以为没有接手入口。
watch(status, (s, prev) => {
  if (s === 'waiting_user' && prev !== 'waiting_user' && allowedTabs.value.includes('recovery')) {
    tab.value = 'recovery'
  }
})

const statusLabels: Record<FlowStatus, string> = {
  queued: '排队中',
  running: '运行中',
  settling: '收尾中',
  waiting_user: '等你处理',
  handed_off: '已接手',
  succeeded: '已完成',
  stopping: '清理中',
  stopped: '已放弃',
}
const callStatusLabels: Record<FlowCall['status'], string> = {
  queued: '排队中', running: '运行中', succeeded: '成功', failed: '失败', interrupted: '中断', cancelled: '已取消',
}
const executionStatusLabels: Record<FlowExecution['status'], string> = {
  queued: '排队中', running: '运行中', succeeded: '成功', failed: '失败', interrupted: '中断', stopped: '已停止',
}
const publishLabels: Record<string, string> = {
  '': '尚未发布', pending: '等待发布', publishing: '发布中', published: '已发布', blocked: '发布受阻',
}

function errorText(e: unknown, fallback: string): string {
  return e instanceof ApiError ? e.message : fallback
}

async function reload() {
  const id = props.flowId
  if (!id) return
  const version = ++requestVersion
  try {
    const [d, h] = await Promise.all([getFlow(id), getFlowHistory(id)])
    if (version !== requestVersion) return
    detail.value = d
    events.value = h.events
    nextCursor.value = h.nextCursor
    error.value = ''
  } catch (e) {
    if (version !== requestVersion) return
    error.value = errorText(e, 'Flow 详情拉取失败')
  }
}

async function loadMoreHistory() {
  if (!nextCursor.value || loadingHistory.value) return
  loadingHistory.value = true
  const id = props.flowId
  const version = requestVersion
  const cursor = nextCursor.value
  try {
    const h = await getFlowHistory(id, cursor)
    if (id !== props.flowId || version !== requestVersion) return
    events.value.push(...h.events)
    nextCursor.value = h.nextCursor
  } catch (e) {
    error.value = errorText(e, '历史拉取失败')
  } finally {
    loadingHistory.value = false
  }
}

async function control(action: 'stop' | 'abandon') {
  const d = detail.value
  if (!d || busy.value || !props.canWrite) return
  if (action === 'abandon' && !window.confirm('放弃后，这个 Flow 会停止且不能再接手。确定放弃？')) return
  busy.value = true
  error.value = ''
  try {
    if (action === 'stop') await stopFlow(props.flowId)
    else await abandonFlow(props.flowId)
    await reload()
  } catch (e) {
    error.value = errorText(e, action === 'stop' ? '停止受理失败' : '放弃受理失败')
  } finally {
    busy.value = false
  }
}

async function republish() {
  if (republishing.value || !props.canWrite) return
  republishing.value = true
  error.value = ''
  try {
    await republishFlow(props.flowId)
    await reload()
  } catch (e) {
    error.value = errorText(e, '重新发布失败')
  } finally {
    republishing.value = false
  }
}

// 「去会话处理」是唯一接手入口（doc/92 §6.2）：跳来源会话，空闲时由父组件代发指针种子，
// 触发一轮主 Agent 恢复轮（读现场 → 解释 → 问卡问方向）。不再有代发方向指令的旧按钮。
function gotoRecovery() {
  if (!detail.value || detail.value.status !== 'waiting_user') return
  emit('goto-recovery', detail.value.flowId, detail.value.sourceSessionId)
}

function startIndependentFlow() {
  if (detail.value?.status === 'stopped') emit('new-flow', detail.value.goal, detail.value.sourceSessionId)
}

function fmtTime(value: string | null): string {
  if (!value) return '—'
  return value.replace('T', ' ').slice(0, 19)
}

function jsonText(value: unknown): string {
  if (value === null || value === undefined) return 'null'
  if (typeof value === 'string') return value
  try { return JSON.stringify(value, null, 2) } catch { return String(value) }
}

function bytes(value: number): string {
  if (value >= 1024 * 1024 * 1024) return `${(value / 1024 / 1024 / 1024).toFixed(1)} GiB`
  if (value >= 1024 * 1024) return `${(value / 1024 / 1024).toFixed(1)} MiB`
  if (value >= 1024) return `${(value / 1024).toFixed(1)} KiB`
  return `${value} B`
}

function tokens(value: number): string {
  return value >= 1000 ? `${(value / 1000).toFixed(1)}k` : String(value)
}

function resourceText(r: FlowResource | null): string {
  if (!r) return '暂无资源快照'
  return `${bytes(r.memoryBytes)} / ${bytes(r.limit.memoryBytes)} · CPU ${r.cpuPercent.toFixed(1)}% · ${r.pids} / ${r.limit.pids} 进程 · ${r.source === 'hard' ? '内核硬上限' : '开发采样软上限'}`
}

const failedCalls = computed(() => detail.value?.calls.filter((c) => c.status === 'failed' || c.status === 'interrupted') ?? [])
const failedExecutions = computed(() => detail.value?.executions.filter((e) => e.status === 'failed' || e.status === 'interrupted') ?? [])
const errorCount = computed(() =>
  failedCalls.value.length + failedExecutions.value.length +
  Number(!!detail.value?.error) + Number(!!detail.value?.settleError),
)

const copiedKey = ref('')
async function copyText(key: string, text: string) {
  try {
    await navigator.clipboard.writeText(text)
  } catch {
    const area = document.createElement('textarea')
    area.value = text
    document.body.appendChild(area)
    area.select()
    document.execCommand('copy')
    area.remove()
  }
  copiedKey.value = key
  if (copyTimer) clearTimeout(copyTimer)
  copyTimer = setTimeout(() => { if (copiedKey.value === key) copiedKey.value = '' }, 1500)
}

onMounted(() => {
  void reload()
  timer = setInterval(() => { if (needsPolling.value) void reload() }, 3000)
  stopMutation = onMutation((evt) => {
    if ((evt.type === 'flows_changed' || evt.type === 'flow_notifications_changed') && evt.id === props.flowId) void reload()
  })
  stopStreamOpen = onEventStreamOpen(() => void reload())
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
  stopMutation?.()
  stopStreamOpen?.()
  if (copyTimer) clearTimeout(copyTimer)
  requestVersion++
})
watch(() => props.flowId, () => {
  detail.value = null
  events.value = []
  nextCursor.value = ''
  error.value = ''
  tab.value = 'calls'
  void reload()
})
</script>

<template>
  <div class="flow-view">
    <div v-if="!detail && !error" class="flow-empty">加载中…</div>
    <div v-else-if="error && !detail" class="flow-error" role="alert">{{ error }}</div>
    <template v-else-if="detail">
      <header class="flow-head">
        <div class="flow-title">
          <span class="flow-badge" :class="`st-${detail.status}`">{{ statusLabels[detail.status] }}</span>
          <span class="flow-goal">{{ detail.goal }}</span>
        </div>
        <div class="flow-meta">
          <span>阶段：{{ detail.currentPhase || '—' }}</span>
          <span>恢复链：{{ detail.recoveryDepth }} / 8</span>
          <span>链进程：已启动 {{ detail.chainProcessCount }} / 已预留 {{ detail.chainProcessReserved }}</span>
          <span>最近心跳：{{ fmtTime(detail.lastHeartbeatAt) }}</span>
        </div>
        <div v-if="detail.health === 'unresponsive'" class="flow-warning">心跳失联；状态尚未改变，不能据此认定进程已退出。</div>
        <div v-if="detail.status === 'settling'" class="flow-warning">正在等在途调用收尾；此时不能并行接手。</div>
        <div v-if="detail.status === 'stopping'" class="flow-warning">
          清理中：停止或放弃已受理，正在确认整棵进程树清空；此时不能去会话处理或再次放弃。
        </div>
        <div v-if="error" class="flow-error" role="alert">{{ error }}</div>
        <div v-if="canWrite" class="flow-actions">
          <button v-if="['queued', 'running', 'settling'].includes(detail.status)" :disabled="busy" class="danger" @click="control('stop')">停止</button>
          <template v-if="detail.status === 'waiting_user'">
            <button type="button" @click="gotoRecovery">去会话处理</button>
            <button :disabled="busy" class="danger" @click="control('abandon')">放弃</button>
          </template>
        </div>
      </header>

      <nav class="flow-tabs" aria-label="Flow 详情">
        <button v-for="item in allowedTabs" :key="item" type="button" :class="{ on: tab === item }" @click="tab = item">
          {{ { history: '历史', executions: '执行', calls: '调用', resources: '资源', errors: '错误', recovery: '恢复与接手', result: '结果' }[item] }}
          <b v-if="item === 'errors' && errorCount" class="tab-count">{{ errorCount }}</b>
        </button>
      </nav>

      <div class="flow-body">
        <section v-show="tab === 'history'" class="flow-pane">
          <div v-if="detail.status === 'stopped'" class="state-card stopped-card">
            <b>这个 Flow 已放弃，不能恢复或接手。</b>
            <p>可以查看历史与已有文件；要继续这项工作时，请在来源会话发起一条独立的新 Flow。</p>
            <button v-if="canWrite" type="button" @click="startIndependentFlow">重新发起独立 /flow</button>
          </div>
          <ol class="flow-events">
            <li v-for="ev in events" :key="ev.eventSeq">
              <span class="ev-seq">#{{ ev.eventSeq }}</span>
              <span class="ev-kind">{{ ev.kind }}</span>
              <span class="ev-text">{{ ev.text }}</span>
              <span class="ev-time">{{ fmtTime(ev.createdAt) }}</span>
            </li>
          </ol>
          <div v-if="!events.length" class="flow-empty">还没有历史事件</div>
          <button v-if="nextCursor" type="button" class="load-more" :disabled="loadingHistory" @click="loadMoreHistory">
            {{ loadingHistory ? '拉取中…' : '加载更多历史' }}
          </button>
        </section>

        <section v-show="tab === 'executions'" class="flow-pane">
          <article v-for="execution in detail.executions" :key="execution.executionId" class="record-card">
            <div class="record-head">
              <b>执行 #{{ execution.attemptNo }}</b>
              <span class="status-badge" :class="`st-${execution.status}`">{{ executionStatusLabels[execution.status] }}</span>
              <span class="record-id">{{ execution.executionId }}</span>
            </div>
            <div class="record-meta">
              <span>开始：{{ fmtTime(execution.startedAt) }}</span>
              <span>结束：{{ fmtTime(execution.finishedAt) }}</span>
              <span>健康：{{ execution.health }}</span>
            </div>
            <div class="resource-line">{{ resourceText(execution.resource) }}</div>
            <div v-if="execution.error" class="error-line">{{ execution.error.code }}: {{ execution.error.message }}</div>
          </article>
          <div v-if="!detail.executions.length" class="flow-empty">还没有执行记录</div>
        </section>

        <section v-show="tab === 'calls'" class="flow-pane">
          <article v-for="call in detail.calls" :key="call.callId" class="record-card call-card">
            <div class="record-head">
              <b>#{{ call.callSeq }} · {{ call.label || call.key || call.agent }}</b>
              <span class="status-badge" :class="`st-${call.status}`">{{ callStatusLabels[call.status] }}</span>
              <span class="record-id">{{ call.phase || '未分阶段' }} / {{ call.agent }}</span>
            </div>
            <div class="record-meta">
              <span>执行：{{ call.executionId }} · 第 {{ call.attemptNo }} 次</span>
              <span>模型轮次：{{ call.modelRounds }}</span>
              <span>Token：↑{{ tokens(call.inputTokens) }} ↓{{ tokens(call.outputTokens) }}</span>
              <span>开始：{{ fmtTime(call.startedAt) }}</span>
              <span>结束：{{ fmtTime(call.finishedAt) }}</span>
            </div>
            <div v-if="call.lastProgress" class="progress-line">{{ call.lastProgress }}</div>
            <div v-if="call.activeCommandCount" class="command-line">
              活动命令 {{ call.activeCommandCount }} 条 · 最早开始 {{ fmtTime(call.activeCommandStartedAt) }}
              <code v-if="call.activeCommand">{{ call.activeCommand }}</code>
              <button v-if="call.activeCommandOutputPath" type="button" @click="emit('open-file', call.activeCommandOutputPath)">查看命令输出</button>
            </div>
            <div class="resource-line">{{ resourceText(call.resource) }}</div>
            <div v-if="call.error" class="error-line">{{ call.error.code }}: {{ call.error.message }}</div>
            <div v-if="call.resultPath" class="file-line">
              <span>调用结果：</span>
              <button type="button" :title="call.resultPath" @click="emit('open-file', call.resultPath)">{{ call.resultPath }}</button>
            </div>
            <details class="prompt-details">
              <summary>查看提示词与输出约束</summary>
              <pre class="flow-pre">{{ call.prompt }}</pre>
              <pre class="flow-pre">{{ jsonText(call.outputSchema) }}</pre>
            </details>
          </article>
          <div v-if="!detail.calls.length" class="flow-empty">还没有调用。未执行到的后续调用不会伪造记录。</div>
        </section>

        <section v-show="tab === 'resources'" class="flow-pane">
          <p class="pane-note">资源由 Driver 读取执行组/调用组；macOS 的 source=soft 是开发采样软上限，不是内核硬限制。</p>
          <div class="resource-grid">
            <article v-for="resource in [
              ...detail.executions.flatMap((e) => e.resource ? [{ id: `执行 #${e.attemptNo}`, value: e.resource }] : []),
              ...detail.calls.flatMap((c) => c.resource ? [{ id: `调用 #${c.callSeq}`, value: c.resource }] : []),
            ]" :key="resource.id" class="resource-card">
              <b>{{ resource.id }}</b>
              <span>内存 {{ bytes(resource.value.memoryBytes) }} / {{ bytes(resource.value.limit.memoryBytes) }}</span>
              <span>CPU {{ resource.value.cpuPercent.toFixed(1) }}%</span>
              <span>进程 {{ resource.value.pids }} / {{ resource.value.limit.pids }}</span>
              <span class="resource-source">{{ resource.value.source === 'hard' ? 'source=hard · 内核硬上限' : 'source=soft · 开发采样软上限' }}</span>
            </article>
          </div>
          <div v-if="!detail.executions.some((e) => e.resource) && !detail.calls.some((c) => c.resource)" class="flow-empty">还没有资源快照</div>
        </section>

        <section v-show="tab === 'errors'" class="flow-pane">
          <article v-if="detail.error" class="error-card">
            <b>Flow 错误</b>
            <span>{{ detail.error.code }}: {{ detail.error.message }}</span>
          </article>
          <article v-if="detail.settleError" class="error-card">
            <b>收尾错误</b>
            <span>{{ detail.settleError.code }}: {{ detail.settleError.message }}</span>
          </article>
          <article v-for="call in failedCalls" :key="call.callId" class="error-card">
            <b>调用 #{{ call.callSeq }} · {{ callStatusLabels[call.status] }}</b>
            <span>{{ call.error?.code || '未提供机器原因' }}: {{ call.error?.message || '进程中断，没有完整业务结果。' }}</span>
            <button v-if="call.resultPath" type="button" @click="emit('open-file', call.resultPath)">查看调用结果文件</button>
          </article>
          <article v-for="execution in failedExecutions" :key="execution.executionId" class="error-card">
            <b>执行 #{{ execution.attemptNo }} · {{ executionStatusLabels[execution.status] }}</b>
            <span>{{ execution.error?.code || '未提供机器原因' }}: {{ execution.error?.message || '执行未正常完成。' }}</span>
          </article>
          <div v-if="!errorCount" class="flow-empty">没有错误</div>
        </section>

        <section v-show="tab === 'recovery'" class="flow-pane">
          <template v-if="detail.status === 'waiting_user'">
            <div class="state-card waiting-card">
              <b>现场已收齐，等你决定怎么继续。</b>
              <p>「去会话处理」回到来源会话并触发一轮主 Agent：它先读现场、向你解释问题，再用问卡问方向；你答完它才决定开新 Flow 还是转 Task，也可以直接点「放弃」。</p>
              <div class="state-actions">
                <button type="button" @click="gotoRecovery">去会话处理</button>
                <button v-if="canWrite" :disabled="busy" class="danger" @click="control('abandon')">放弃这个 Flow</button>
              </div>
            </div>
          </template>
          <template v-else-if="detail.status === 'handed_off'">
            <div class="state-card">
              <b>责任已交给会话 Task 或继任 Flow。</b>
              <p>旧 Flow 不再执行，也不会因 Task 完成而自动发布结果。</p>
              <div v-if="detail.linkedTaskIds.length" class="link-list">
                <span>关联 Task</span>
                <button v-for="taskId in detail.linkedTaskIds" :key="taskId" type="button" @click="emit('open-task', taskId)">{{ taskId }}</button>
              </div>
              <div v-if="detail.recoveryOf" class="link-list">
                <span>恢复自</span>
                <button type="button" @click="emit('open-flow', detail.recoveryOf)">{{ detail.recoveryOf }}</button>
              </div>
              <div v-if="detail.handoffFlowId" class="link-list">
                <span>继任 Flow</span>
                <button type="button" @click="emit('open-flow', detail.handoffFlowId)">{{ detail.handoffFlowId }}</button>
              </div>
            </div>
          </template>
          <template v-else-if="detail.status === 'stopping'">
            <div class="state-card">清理中。只有确认进程组清空后，才会进入 waiting_user 或 stopped。</div>
          </template>
          <template v-else-if="detail.status === 'stopped'">
            <div class="state-card">
              <b>已放弃，不能再接手。</b>
              <button type="button" @click="startIndependentFlow">重新发起独立 /flow</button>
            </div>
          </template>
          <div v-else class="flow-empty">当前状态没有待处理的接手动作。</div>
          <dl class="flow-facts">
            <dt>来源会话</dt><dd>{{ detail.sourceSessionId }}</dd>
            <dt>recoveryOf</dt><dd>{{ detail.recoveryOf || '—' }}</dd>
            <dt>恢复深度</dt><dd>{{ detail.recoveryDepth }} / 8</dd>
            <dt>链进程</dt><dd>已启动 {{ detail.chainProcessCount }} · 已预留 {{ detail.chainProcessReserved }}</dd>
          </dl>
        </section>

        <section v-show="tab === 'result'" class="flow-pane result-pane">
          <template v-if="detail.status === 'succeeded'">
            <div v-if="!detail.hasResult" class="flow-empty">尚无最终结果</div>
            <pre v-else class="flow-pre result-pre">{{ jsonText(detail.result) }}</pre>
            <div class="flow-publish" :class="`ps-${detail.resultPublishStatus}`">
              <span class="fp-label">{{ publishLabels[detail.resultPublishStatus] }}</span>
              <button v-if="detail.resultPublishStatus === 'published' && detail.resultPath" type="button" @click="emit('open-file', detail.resultPath)">{{ detail.resultPath }}</button>
              <span v-if="detail.resultPublishStatus === 'blocked'" class="error-line">{{ detail.resultPublishError }}</span>
              <button v-if="detail.resultPublishStatus === 'blocked' && canWrite" type="button" :disabled="republishing" @click="republish">
                {{ republishing ? '重发中…' : '重新发布' }}
              </button>
            </div>
          </template>
          <div v-else class="flow-empty">只有成功状态会展示最终结果与发布操作。</div>
        </section>
      </div>

      <footer class="flow-foot">
        <span>创建 {{ fmtTime(detail.createdAt) }}</span>
        <span>开始 {{ fmtTime(detail.startedAt) }}</span>
        <span>结束 {{ fmtTime(detail.finishedAt) }}</span>
        <span>Flow {{ detail.flowId }}</span>
      </footer>
    </template>
  </div>
</template>

<style scoped>
button { height: 32px; border: 1px solid var(--tako-border, #d8dee6); background: #fff; border-radius: 8px; padding: 0 0.7rem; font-size: 13px; font-weight: 500; cursor: pointer; }
button:hover:not(:disabled) { background: var(--hover, rgba(0, 0, 0, 0.05)); }
button:disabled { opacity: 0.55; cursor: default; }
.flow-view { display: flex; flex-direction: column; gap: 10px; height: 100%; min-height: 0; overflow: hidden; padding: 12px; }
.flow-head { display: flex; flex-direction: column; gap: 7px; }
.flow-title { display: flex; align-items: flex-start; gap: 8px; font-weight: 600; }
.flow-badge, .status-badge { flex: none; padding: 1px 8px; border-radius: 10px; font-size: 12px; background: #eef; }
.st-queued, .st-running { background: #e6f0ff; } .st-settling { background: #eef; }
.st-waiting_user { background: #fff3d6; color: #963; } .st-stopping { background: #ffe9e0; color: #a51; }
.st-succeeded { background: #e6f7e6; } .st-failed, .st-interrupted { background: #fde8e8; color: #a22; }
.st-cancelled, .st-stopped { background: #eee; color: #666; } .st-handed_off { background: #ede9fe; color: #6941c6; }
.flow-goal { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.flow-meta, .record-meta { display: flex; gap: 12px; color: var(--tako-muted, #888); font-size: 12px; flex-wrap: wrap; }
.flow-actions, .state-actions { display: flex; gap: 6px; flex-wrap: wrap; }
.danger { border-color: var(--danger, #d92d20); color: var(--danger, #d92d20); }
.danger:hover:not(:disabled) { background: var(--danger-soft, #fef3f2); }
.flow-warning, .flow-error { background: #fff8e0; border: 1px solid #f0d060; padding: 6px 9px; border-radius: 6px; font-size: 13px; }
.flow-error { background: #fef3f2; border-color: #fecdca; color: #a22; }
.flow-tabs { display: flex; gap: 4px; flex-wrap: wrap; border-bottom: 1px solid var(--tako-border, #e3e8ef); }
.flow-tabs button { border: none; background: transparent; font-weight: 400; border-bottom: 2px solid transparent; border-radius: 0; }
.flow-tabs button.on { border-bottom-color: var(--tako-accent, #3567d6); font-weight: 600; }
.tab-count { color: #a22; margin-left: 4px; }
.flow-body { flex: 1; min-height: 0; overflow-y: auto; display: flex; flex-direction: column; }
.flow-pane { display: flex; flex-direction: column; gap: 8px; }
.flow-empty { color: var(--tako-muted, #888); padding: 12px; }
.pane-note { margin: 0; color: var(--tako-muted, #777); font-size: 12px; line-height: 1.6; }
.flow-events { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 5px; }
.flow-events li { display: flex; gap: 8px; font-size: 13px; align-items: baseline; flex-wrap: wrap; }
.ev-seq { color: var(--tako-muted, #999); min-width: 34px; }
.ev-kind { min-width: 150px; font-family: var(--tako-mono, monospace); font-size: 12px; }
.ev-text { flex: 1; min-width: 160px; overflow-wrap: anywhere; }
.ev-time { color: var(--tako-muted, #999); font-size: 11px; }
.load-more { align-self: flex-start; }
.record-card, .resource-card, .error-card, .state-card { border: 1px solid var(--tako-border, #d8dee6); border-radius: 8px; padding: 9px 10px; display: flex; flex-direction: column; gap: 6px; min-width: 0; }
.record-head { display: flex; gap: 8px; align-items: baseline; flex-wrap: wrap; }
.record-id { margin-left: auto; color: var(--tako-muted, #888); font-size: 11px; overflow-wrap: anywhere; }
.resource-line { font-size: 12px; color: var(--tako-muted, #666); line-height: 1.5; }
.progress-line { font-size: 13px; overflow-wrap: anywhere; }
.command-line { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; font-size: 12px; background: #fff8e0; padding: 5px 8px; border-radius: 6px; }
.command-line code { overflow-wrap: anywhere; }
.command-line button { height: 24px; font-size: 11px; }
.error-line { color: #a22; font-size: 12px; overflow-wrap: anywhere; }
.file-line { display: flex; gap: 6px; align-items: center; font-size: 12px; flex-wrap: wrap; }
.file-line button { height: auto; border: 0; background: transparent; color: var(--tako-accent, #3567d6); padding: 0; max-width: 100%; overflow-wrap: anywhere; text-align: left; }
.prompt-details { font-size: 12px; color: var(--tako-muted, #666); }
.prompt-details summary { cursor: pointer; }
.flow-pre { background: var(--tako-code-bg, #f6f8fa); padding: 8px; border-radius: 6px; font-size: 12px; white-space: pre-wrap; word-break: break-word; max-height: 280px; overflow-y: auto; margin: 0; }
.resource-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
.resource-card { font-size: 12px; gap: 4px; overflow-wrap: anywhere; }
.resource-source { color: var(--tako-muted, #888); }
.state-card { font-size: 13px; line-height: 1.6; }
.state-card p { margin: 0; }
.waiting-card { background: #fffdf5; border-color: #f0d060; }
.stopped-card { background: #fafafa; }
.link-list { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.link-list button { height: 26px; font-size: 12px; }
.flow-facts { display: grid; grid-template-columns: max-content minmax(0, 1fr); gap: 5px 12px; font-size: 12px; margin: 8px 0 0; }
.flow-facts dt { color: var(--tako-muted, #888); }
.flow-facts dd { margin: 0; overflow-wrap: anywhere; }
.result-pre { flex: 1; min-height: 160px; max-height: none; }
.flow-publish { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; font-size: 12px; }
.flow-publish > button:not(:last-child) { max-width: 100%; overflow-wrap: anywhere; }
.fp-label { color: var(--tako-muted, #777); }
.ps-blocked { color: #a22; }
.flow-foot { display: flex; gap: 14px; color: var(--tako-muted, #999); font-size: 11px; flex-wrap: wrap; }
@media (max-width: 860px) {
  .flow-view { padding: 10px; }
  .flow-tabs button { padding: 0 8px; }
  .record-id { margin-left: 0; width: 100%; }
  .resource-grid { grid-template-columns: minmax(0, 1fr); }
  .ev-kind { min-width: 0; }
}
</style>
