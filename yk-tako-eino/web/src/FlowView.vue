<script setup lang="ts">
// FlowView.vue — Dynamic Workflow / Flow 的详情视图（doc/85 §12.2；施工包 §12.2）。
// 桌面右侧标签与移动全屏 Dialog 复用同一个组件、同一个 flowId 定位源：
// 历史（eventSeq 排序）/ 运行（phase+callSeq）/ 脚本（只读）/ 结果 / 操作 / 处理卡。
// 所有状态来自 Flow API；flows_changed 事件只触发失效重拉（mutation.ts）。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  getFlow, getFlowSteps, getFlowHistory, pauseFlow, resumeFlow, stopFlow, resolveFlowCall, republishFlow,
  type FlowDetail, type FlowStep, type FlowEvent, type FlowCall,
} from './flowApi'
import { onMutation } from './mutation'
import { ApiError } from './api'

const props = defineProps<{ flowId: string; canWrite: boolean }>()
const emit = defineEmits<{ (e: 'open-file', path: string): void }>()

const detail = ref<FlowDetail | null>(null)
const steps = ref<FlowStep[]>([])
const events = ref<FlowEvent[]>([])
const error = ref('')
const busy = ref(false)
const openStep = ref<number | null>(null)
const tab = ref<'history' | 'calls' | 'script' | 'result'>('history')
let timer: ReturnType<typeof setInterval> | null = null
let stopWatch: (() => void) | null = null

// 终态的 Flow 不再轮询；活跃状态每 3s 重拉（轮询是正确性兜底，事件只是加速）。
const active = computed(() => {
  const s = detail.value?.status ?? ''
  return !['succeeded', 'failed', 'stopped'].includes(s)
})

async function reload() {
  try {
    detail.value = await getFlow(props.flowId)
    error.value = ''
    const [st, ev] = await Promise.all([
      getFlowSteps(props.flowId),
      getFlowHistory(props.flowId),
    ])
    steps.value = st.steps
    events.value = ev.events
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : '拉取失败'
  }
}

onMounted(() => {
  void reload()
  timer = setInterval(() => { if (active.value) void reload() }, 3000)
  stopWatch = onMutation((evt) => {
    if (evt.type === 'flows_changed' && evt.id === props.flowId) void reload()
  })
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
  stopWatch?.()
})
watch(() => props.flowId, () => void reload())

const callsByPhase = computed(() => {
  const map = new Map<string, FlowCall[]>()
  for (const c of detail.value?.calls ?? []) {
    const key = c.phase || ''
    if (!map.has(key)) map.set(key, [])
    map.get(key)!.push(c)
  }
  return [...map.entries()].sort((a, b) => a[0].localeCompare(b[0]))
})

const statusText = computed(() => detail.value?.status ?? '')
const statusClass = computed(() => `st-${statusText.value}`)

async function control(kind: 'pause' | 'resume' | 'stop') {
  if (busy.value || !props.canWrite) return
  busy.value = true
  try {
    if (kind === 'pause') await pauseFlow(props.flowId)
    else if (kind === 'resume') await resumeFlow(props.flowId)
    else await stopFlow(props.flowId)
    await reload()
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : '操作失败'
  } finally {
    busy.value = false
  }
}

// 结果发布重试（doc/89 §2.4）：仅 blocked 可 republish；成功回置 pending，
// 实际发布由下一轮 reconcile 领走，flows_changed 事件会把状态推回来。
const republishing = ref(false)
async function republish() {
  if (republishing.value || !props.canWrite) return
  republishing.value = true
  try {
    await republishFlow(props.flowId)
    await reload()
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : '操作失败'
  } finally {
    republishing.value = false
  }
}

// —— 处理卡（outcome_unknown）——
const showResolve = ref<FlowCall | null>(null)
const decision = ref<'accept_evidence' | 'abandon'>('accept_evidence')
const evidenceKind = ref<'journal_result' | 'file'>('journal_result')
const journalSeq = ref('')
const filePath = ref('')
const fileSha = ref('')
const resolveError = ref('')
const resolving = ref(false)

function openResolve(call: FlowCall) {
  showResolve.value = call
  resolveError.value = ''
  decision.value = 'accept_evidence'
  evidenceKind.value = 'journal_result'
  journalSeq.value = ''
  filePath.value = ''
  fileSha.value = ''
}

async function submitResolve() {
  const call = showResolve.value
  if (!call || !call.incident || resolving.value) return
  const pending = call.incident.items.find((i) => i.status === 'pending')
  if (!pending) return
  resolving.value = true
  resolveError.value = ''
  try {
    if (decision.value === 'abandon') {
      await resolveFlowCall(props.flowId, call.callId, {
        incidentVersion: call.incident.version, incidentId: '', decision: 'abandon', evidence: null,
      })
    } else if (evidenceKind.value === 'journal_result') {
      await resolveFlowCall(props.flowId, call.callId, {
        incidentVersion: call.incident.version, incidentId: pending.incidentId,
        decision: 'accept_evidence',
        evidence: { kind: 'journal_result', journalSeq: Number(journalSeq.value) },
      })
    } else {
      await resolveFlowCall(props.flowId, call.callId, {
        incidentVersion: call.incident.version, incidentId: pending.incidentId,
        decision: 'accept_evidence',
        evidence: { kind: 'file', path: filePath.value, sha256: fileSha.value.trim() },
      })
    }
    showResolve.value = null
    await reload()
  } catch (e) {
    resolveError.value = e instanceof ApiError ? e.message : '处理失败'
  } finally {
    resolving.value = false
  }
}

function fmtTime(s: string | null): string {
  if (!s) return ''
  return s.replace('T', ' ').slice(0, 19)
}

function jsonText(v: unknown): string {
  if (v === null || v === undefined) return 'null'
  if (typeof v === 'string') return v
  try { return JSON.stringify(v, null, 2) } catch { return String(v) }
}

const pendingTotal = computed(() =>
  (detail.value?.calls ?? []).reduce((n, c) => n + (c.incident?.pendingCount ?? 0), 0))
</script>

<template>
  <div class="flow-view">
    <div v-if="!detail && !error" class="flow-loading">加载中…</div>
    <div v-else-if="error && !detail" class="flow-error">{{ error }}</div>
    <template v-else-if="detail">
      <header class="flow-head">
        <div class="flow-title">
          <span class="flow-badge" :class="statusClass">{{ statusText }}</span>
          <span class="flow-goal">{{ detail.goal }}</span>
        </div>
        <div class="flow-meta">
          <span>阶段：{{ detail.currentPhase || '—' }}</span>
          <span>epoch {{ detail.driverEpoch }}</span>
          <span v-if="detail.health === 'unresponsive'" class="flow-unresp">心跳失联（unresponsive）</span>
          <span v-if="detail.status === 'interrupted'" class="flow-unresp">中断（需显式继续）</span>
        </div>
        <div v-if="canWrite" class="flow-actions">
          <button :disabled="busy || !['running', 'queued', 'pausing'].includes(detail.status)"
                  @click="control('pause')">暂停</button>
          <button :disabled="busy || pendingTotal > 0 ||
                  !['paused', 'stopped', 'interrupted', 'pausing'].includes(detail.status)"
                  @click="control('resume')">继续</button>
          <button :disabled="busy || ['succeeded', 'failed', 'stopped'].includes(detail.status)"
                  class="danger" @click="control('stop')">停止</button>
        </div>
        <div v-if="pendingTotal > 0" class="flow-review-hint">
          有 {{ pendingTotal }} 个未知副作用待处理；全部处理完才能继续。
        </div>
      </header>

      <nav class="flow-tabs">
        <button :class="{ on: tab === 'history' }" @click="tab = 'history'">历史</button>
        <button :class="{ on: tab === 'calls' }" @click="tab = 'calls'">调用</button>
        <button :class="{ on: tab === 'script' }" @click="tab = 'script'">脚本</button>
        <button :class="{ on: tab === 'result' }" @click="tab = 'result'">结果</button>
      </nav>

      <section v-show="tab === 'history'" class="flow-pane">
        <ol class="flow-events">
          <li v-for="ev in events" :key="ev.eventSeq">
            <span class="ev-seq">#{{ ev.eventSeq }}</span>
            <span class="ev-kind" :class="'k-' + ev.kind">{{ ev.kind }}</span>
            <span class="ev-text">{{ ev.text }}</span>
            <button v-if="ev.stepSeq !== null" class="ev-open" @click="openStep = ev.stepSeq">
              step {{ ev.stepSeq }}
            </button>
          </li>
        </ol>
        <div v-if="openStep !== null" class="flow-step-detail">
          <div class="step-head">
            <b>step {{ openStep }}</b>
            <button @click="openStep = null">收起</button>
          </div>
          <template v-for="st in steps.filter((x) => x.stepSeq === openStep)" :key="st.stepSeq">
            <pre class="flow-pre">output：{{ jsonText(st.agentOutput) }}</pre>
            <pre class="flow-pre">input：{{ jsonText(st.agentInput) }}</pre>
            <pre v-if="st.state === 'returned'" class="flow-pre">value：{{ jsonText(st.value) }}</pre>
            <pre v-if="st.state === 'thrown'" class="flow-pre">error：{{ jsonText(st.error) }}</pre>
          </template>
        </div>
      </section>

      <section v-show="tab === 'calls'" class="flow-pane">
        <div v-for="[phase, calls] in callsByPhase" :key="phase" class="flow-phase">
          <div class="phase-name">{{ phase || '（未分阶段）' }}</div>
          <div v-for="c in calls" :key="c.callId" class="flow-call">
            <span class="call-seq">#{{ c.callSeq }}</span>
            <span class="call-status" :class="'cs-' + c.status">{{ c.status }}</span>
            <b>{{ c.label || c.key || c.agent }}</b>
            <span class="call-agent">{{ c.agent }}</span>
            <span v-if="c.error" class="call-err">{{ c.error.code }}: {{ c.error.message }}</span>
            <button v-if="c.incident && c.incident.pendingCount > 0" class="call-resolve"
                    @click="openResolve(c)">
              处理未知副作用（{{ c.incident.pendingCount }}）
            </button>
          </div>
        </div>
        <div v-if="!detail.calls.length" class="flow-empty">还没有调用</div>
      </section>

      <section v-show="tab === 'script'" class="flow-pane">
        <div class="script-label">args</div>
        <pre class="flow-pre">{{ jsonText(detail.args) }}</pre>
        <div class="script-label">allowAgents</div>
        <pre class="flow-pre">{{ detail.allowAgents.join(', ') }}</pre>
        <div class="script-label">脚本（创建后不可修改）</div>
        <pre class="flow-pre">{{ detail.script }}</pre>
      </section>

      <section v-show="tab === 'result'" class="flow-pane">
        <div v-if="!detail.hasResult" class="flow-empty">尚无最终结果</div>
        <template v-else>
          <div v-if="detail.error" class="call-err">{{ detail.error.code }}: {{ detail.error.message }}</div>
          <pre class="flow-pre">{{ jsonText(detail.result) }}</pre>
        </template>
        <!-- 结果发布（doc/89）：published 给文件入口（点开右侧预览，路径可复制）；
             blocked 给机器原因 + 重新发布；pending/publishing 只显示进行中。 -->
        <div v-if="detail.resultPublishStatus" class="flow-publish" :class="'ps-' + detail.resultPublishStatus">
          <template v-if="detail.resultPublishStatus === 'published'">
            <span class="fp-label">结果已发布到项目文件</span>
            <button type="button" class="fp-file" :title="detail.resultPath"
                    @click="emit('open-file', detail.resultPath)">{{ detail.resultPath }}</button>
          </template>
          <template v-else-if="detail.resultPublishStatus === 'blocked'">
            <span class="fp-label warn">结果发布受阻{{ detail.resultPublishError ? `：${detail.resultPublishError}` : '' }}</span>
            <button v-if="canWrite" type="button" :disabled="republishing" @click="republish">
              {{ republishing ? '重发中…' : '重新发布' }}
            </button>
          </template>
          <span v-else class="fp-label">结果发布中…</span>
        </div>
        <div class="flow-meta">
          <span>来源 run：{{ detail.sourceRunId }}</span>
        </div>
      </section>

      <footer class="flow-foot">
        <span>创建 {{ fmtTime(detail.createdAt) }}</span>
        <span v-if="detail.finishedAt">结束 {{ fmtTime(detail.finishedAt) }}</span>
        <span v-if="detail.lastHeartbeatAt">心跳 {{ fmtTime(detail.lastHeartbeatAt) }}</span>
      </footer>
    </template>

    <!-- 处理卡（复用同一视图，abandon 明示放弃整个 call） -->
    <div v-if="showResolve" class="resolve-mask" @click.self="showResolve = null">
      <div class="resolve-card">
        <h3>处理未知副作用（call #{{ showResolve.callSeq }}）</h3>
        <div v-for="it in showResolve.incident?.items ?? []" :key="it.incidentId" class="incident-row">
          <span class="incident-st" :class="'is-' + it.status">{{ it.status }}</span>
          <code>{{ it.toolName }}</code>
          <span>{{ it.toolCallId }}</span>
        </div>
        <label class="resolve-field">
          <input v-model="decision" type="radio" value="accept_evidence" />
          提交证据（不重做原动作；全部项接受后才能继续 Flow）
        </label>
        <label class="resolve-field">
          <input v-model="decision" type="radio" value="abandon" />
          放弃整个调用（outcome_abandoned，回给脚本一条明确失败）
        </label>
        <template v-if="decision === 'accept_evidence'">
          <label class="resolve-field">
            <input v-model="evidenceKind" type="radio" value="journal_result" />
            持久工具结果（journal_result）
          </label>
          <input v-if="evidenceKind === 'journal_result'" v-model="journalSeq"
                 class="resolve-input" placeholder="journalSeq（见 dev journal）" />
          <label class="resolve-field">
            <input v-model="evidenceKind" type="radio" value="file" />
            文件核验（file，仅 write_file/edit_file）
          </label>
          <template v-if="evidenceKind === 'file'">
            <input v-model="filePath" class="resolve-input" placeholder="path（与原调用完全相同）" />
            <input v-model="fileSha" class="resolve-input" placeholder="sha256（64 位小写）" />
          </template>
        </template>
        <div v-if="resolveError" class="call-err">{{ resolveError }}</div>
        <div class="resolve-actions">
          <button :disabled="resolving" @click="showResolve = null">取消</button>
          <button :disabled="resolving" class="primary" @click="submitResolve">保存决定</button>
        </div>
        <p class="resolve-note">保存决定不会启动模型；全部项处理完显式点「继续」才推进。</p>
      </div>
    </div>
  </div>
</template>

<style scoped>
.flow-view { display: flex; flex-direction: column; gap: 10px; height: 100%; overflow-y: auto; padding: 8px; }
.flow-loading, .flow-error, .flow-empty { color: var(--tako-muted, #888); padding: 12px; }
.flow-head { display: flex; flex-direction: column; gap: 6px; }
.flow-title { display: flex; align-items: center; gap: 8px; font-weight: 600; }
.flow-badge { padding: 1px 8px; border-radius: 10px; font-size: 12px; background: #eef; }
.st-succeeded { background: #e6f7e6; } .st-failed { background: #fde8e8; color: #a22; }
/* 结果发布状态（doc/89）：文件入口可点，blocked 给原因与重试。 */
.flow-publish { display: flex; align-items: center; gap: 8px; margin: 8px 0; flex-wrap: wrap; }
.fp-label { font-size: 12px; color: var(--tako-muted, #888); }
.fp-label.warn { color: #a22; }
.fp-file {
  border: 1px solid var(--tako-border, #d8dee6);
  border-radius: 8px;
  background: #fff;
  padding: 4px 10px;
  cursor: pointer;
  font-size: 12px;
  max-width: 100%;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.fp-file:hover { background: var(--hover, rgba(0, 0, 0, 0.05)); }
.st-running { background: #e6f0ff; } .st-needs_review { background: #fff3d6; color: #963; }
.flow-unresp { color: #b00; font-weight: 600; }
.flow-goal { flex: 1; }
.flow-meta { display: flex; gap: 12px; color: var(--tako-muted, #888); font-size: 12px; flex-wrap: wrap; }
.flow-actions { display: flex; gap: 6px; }
.flow-actions button { padding: 3px 12px; }
.flow-actions .danger { color: #a22; }
.flow-review-hint { background: #fff8e0; border: 1px solid #f0d060; padding: 4px 8px; border-radius: 6px; font-size: 13px; }
.flow-tabs { display: flex; gap: 4px; }
.flow-tabs button { border: none; background: transparent; padding: 4px 10px; cursor: pointer; border-bottom: 2px solid transparent; }
.flow-tabs button.on { border-bottom-color: var(--tako-accent, #3567d6); font-weight: 600; }
.flow-pane { display: flex; flex-direction: column; gap: 6px; }
.flow-events { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 2px; }
.flow-events li { display: flex; gap: 8px; font-size: 13px; align-items: baseline; }
.ev-seq { color: var(--tako-muted, #999); min-width: 34px; }
.ev-kind { min-width: 110px; }
.k-agent_result { color: #2a7; } .k-agent_requested, .k-agent_running { color: #36c; }
.k-failed, .k-stopped { color: #a22; } .k-incident_opened { color: #c60; }
.ev-open { font-size: 11px; padding: 0 6px; cursor: pointer; }
.flow-step-detail { border: 1px solid var(--tako-border, #ddd); border-radius: 8px; padding: 8px; }
.step-head { display: flex; justify-content: space-between; margin-bottom: 4px; }
.flow-pre { background: var(--tako-code-bg, #f6f8fa); padding: 6px 8px; border-radius: 6px;
  font-size: 12px; white-space: pre-wrap; word-break: break-all; max-height: 220px; overflow-y: auto; margin: 0; }
.flow-phase { margin-bottom: 6px; }
.phase-name { font-weight: 600; font-size: 13px; color: var(--tako-muted, #666); }
.flow-call { display: flex; gap: 8px; align-items: baseline; padding: 2px 0; font-size: 13px; flex-wrap: wrap; }
.call-seq { color: var(--tako-muted, #999); }
.call-status { font-size: 11px; padding: 0 6px; border-radius: 8px; background: #eee; }
.cs-succeeded { background: #e6f7e6; } .cs-failed, .cs-outcome_unknown { background: #fde8e8; color: #a22; }
.cs-running { background: #e6f0ff; }
.call-agent { color: var(--tako-muted, #888); }
.call-err { color: #a22; font-size: 12px; }
.call-resolve { font-size: 12px; padding: 1px 8px; cursor: pointer; }
.script-label { font-size: 12px; color: var(--tako-muted, #666); margin-top: 4px; }
.flow-foot { display: flex; gap: 14px; color: var(--tako-muted, #999); font-size: 11px; }
.resolve-mask { position: fixed; inset: 0; background: rgba(0,0,0,.35); display: flex;
  align-items: center; justify-content: center; z-index: 60; }
.resolve-card { background: #fff; border-radius: 10px; padding: 16px; width: min(480px, 92vw);
  max-height: 86vh; overflow-y: auto; display: flex; flex-direction: column; gap: 8px; }
.resolve-card h3 { margin: 0 0 4px; font-size: 15px; }
.incident-row { display: flex; gap: 8px; font-size: 12px; align-items: baseline; }
.incident-st { padding: 0 6px; border-radius: 8px; background: #eee; font-size: 11px; }
.is-pending { background: #fff3d6; color: #963; } .is-accepted { background: #e6f7e6; }
.is-abandoned { background: #eee; }
.resolve-field { display: flex; gap: 6px; align-items: center; font-size: 13px; }
.resolve-input { padding: 4px 8px; border: 1px solid var(--tako-border, #ccc); border-radius: 6px; }
.resolve-actions { display: flex; justify-content: flex-end; gap: 8px; }
.resolve-actions .primary { background: var(--tako-accent, #3567d6); color: #fff; }
.resolve-note { font-size: 11px; color: var(--tako-muted, #888); margin: 0; }
</style>
