<script setup lang="ts">
// FlowDock.vue — 会话 Flow 卡与详情容器。桌面保留拖拽/收起，移动端使用全屏详情。
// flowFocus 是父组件定位入口：通知可按 flowId 打开详情，不依赖该 Flow 已出现在当前会话列表。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import FlowView from './FlowView.vue'
import { getFlow, listWorkspaceFlows, type FlowDetail, type FlowListItem } from './flowApi'
import { onEventStreamOpen, onMutation } from './mutation'
import { readTenant } from './auth'

const props = defineProps<{
  workspaceId: string
  sessionId: string
  canWrite: boolean
  flowFocus?: { flowId: string; nonce: number }
}>()
const emit = defineEmits<{
  (e: 'open-file', path: string): void
  (e: 'open-flow', flowId: string): void
  (e: 'goto-recovery', flowId: string, sessionId: string): void
  (e: 'open-task', taskId: string): void
  (e: 'new-flow', goal: string, sessionId: string): void
}>()

const flows = ref<FlowListItem[]>([])
const openFlowId = ref('')
const listError = ref('')
// focusCard 是「返回时列表里没有 focus Flow」的兜底卡：从通知进详情、列表尚未对齐
// 或竞态下切会话时，返回至少能看到当前这一条，不甩空态。服务端列表一旦含它即丢弃。
const focusCard = ref<FlowListItem | null>(null)
const dockOpen = ref(localStorage.getItem('tako.flowDock') !== '0')
const dockWidth = ref(Number(localStorage.getItem('tako.flowDock.width')) || 0)
let timer: ReturnType<typeof setInterval> | null = null
let stopMutation: (() => void) | null = null
let stopStreamOpen: (() => void) | null = null
let requestVersion = 0

const canWrite = computed(() => props.canWrite && readTenant().role !== 'viewer')
// v2 终态集合：handed_off 已交接、stopped 已放弃，都不再作为活跃 Flow 计数。
const activeCount = computed(() => flows.value.filter((f) => !['handed_off', 'succeeded', 'stopped'].includes(f.status)).length)
const hasSurface = computed(() => flows.value.length > 0 || !!props.flowFocus?.flowId)

const FD_MIN = 300
const fdMax = () => Math.max(FD_MIN, Math.min(920, Math.round(window.innerWidth * 0.42)))
const dockStyle = computed(() => {
  if (!dockWidth.value) return undefined
  const width = Math.min(Math.max(dockWidth.value, FD_MIN), fdMax())
  return { '--fd-w': `${width}px` }
})

async function reload() {
  const workspaceId = props.workspaceId
  const sessionId = props.sessionId
  const version = ++requestVersion
  if (!workspaceId || !sessionId) {
    flows.value = mergeFocusCard([])
    listError.value = ''
    return
  }
  try {
    const d = await listWorkspaceFlows(workspaceId, sessionId)
    if (version !== requestVersion) return
    flows.value = mergeFocusCard(d.flows)
    listError.value = ''
  } catch {
    if (version !== requestVersion) return
    listError.value = 'Flow 列表拉取失败；下次事件或轮询会重试。'
  }
}

// 服务端列表若已包含 focus 卡同一条，兜底卡立即丢掉；focus 换了也不再挂着旧卡。
function mergeFocusCard(list: FlowListItem[]): FlowListItem[] {
  const card = focusCard.value
  if (!card) return list
  const focusId = props.flowFocus?.flowId
  if (!focusId || focusId !== card.flowId || list.some((f) => f.flowId === card.flowId)) {
    focusCard.value = null
    return list
  }
  return [card, ...list]
}

// FlowDetail → FlowListItem：兜底卡只需要列表卡渲染的字段，counts 从 calls 归并。
function flowCardFromDetail(detail: FlowDetail): FlowListItem {
  const counts = { total: 0, queued: 0, running: 0, succeeded: 0, failed: 0, interrupted: 0, cancelled: 0, attention: 0 }
  for (const call of detail.calls) {
    counts.total += 1
    if (call.status in counts) counts[call.status] += 1
  }
  if (detail.status === 'waiting_user') counts.attention = 1
  return {
    flowId: detail.flowId,
    goal: detail.goal,
    status: detail.status,
    currentPhase: detail.currentPhase,
    counts,
    sourceSessionId: detail.sourceSessionId,
    sourceRunId: detail.sourceRunId,
    recoveryOf: detail.recoveryOf,
    recoveryDepth: detail.recoveryDepth,
    chainProcessCount: detail.chainProcessCount,
    resultPath: detail.resultPath,
    resultPublishStatus: detail.resultPublishStatus,
    createdAt: detail.createdAt,
    updatedAt: detail.updatedAt,
  }
}

// 返回列表：先清详情；若 focus 的 Flow 不在当前列表（切会话竞态／列表尚未对齐），
// getFlow 补一张卡插到列表头。补卡也失败才显示空态（文案指向来源会话）。
async function closeDetail() {
  const focusId = props.flowFocus?.flowId || openFlowId.value
  openFlowId.value = ''
  if (!focusId || flows.value.some((f) => f.flowId === focusId)) return
  try {
    focusCard.value = flowCardFromDetail(await getFlow(focusId))
    flows.value = mergeFocusCard(flows.value)
  } catch {
    // 兜底失败：留空态文案，不假装列表里有东西。
  }
}

watch(() => props.flowFocus?.nonce, (nonce) => {
  const flowId = props.flowFocus?.flowId
  if (nonce && flowId) {
    openFlowId.value = flowId
    dockOpen.value = true
  }
}, { immediate: true })

// 切会话时默认收起详情；但父组件若正用 flowFocus 定位某条 Flow（「去会话处理」），
// 必须保留／重开详情——否则 session 变更会在 focus 生效后把 openFlowId 抹掉，按钮像坏了。
watch(() => [props.workspaceId, props.sessionId], () => {
  const focusId = props.flowFocus?.flowId
  if (focusId) {
    openFlowId.value = focusId
    dockOpen.value = true
  } else {
    openFlowId.value = ''
  }
  void reload()
})

onMounted(() => {
  void reload()
  timer = setInterval(() => { if (activeCount.value) void reload() }, 5000)
  stopMutation = onMutation((evt) => {
    if (evt.type === 'flows_changed' || evt.type === 'flow_notifications_changed') void reload()
  })
  stopStreamOpen = onEventStreamOpen(() => void reload())
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
  stopMutation?.()
  stopStreamOpen?.()
  requestVersion++
})

function setDockOpen(value: boolean) {
  dockOpen.value = value
  localStorage.setItem('tako.flowDock', value ? '1' : '0')
}

// 详情里的「去会话处理」带 flowId 钉开详情：跳来源会话，空闲时父组件代发指针种子（统一入口）。
function onGotoRecovery(flowId: string, sessionId: string) {
  emit('goto-recovery', flowId, sessionId)
}

let fdDrag: { x: number; start: number } | null = null
function onFdGripDown(ev: PointerEvent) {
  ev.preventDefault()
  const el = ev.currentTarget as HTMLElement
  el.setPointerCapture(ev.pointerId)
  const dock = el.closest('.flow-dock') as HTMLElement | null
  const width = dock?.getBoundingClientRect().width
  fdDrag = { x: ev.clientX, start: width ? Math.round(width) : dockWidth.value || 420 }
}
function onFdGripMove(ev: PointerEvent) {
  if (!fdDrag) return
  dockWidth.value = Math.min(fdMax(), Math.max(FD_MIN, fdDrag.start + (fdDrag.x - ev.clientX)))
}
function onFdGripUp(ev: PointerEvent) {
  if (!fdDrag) return
  fdDrag = null
  const el = ev.currentTarget as HTMLElement
  if (el.hasPointerCapture(ev.pointerId)) el.releasePointerCapture(ev.pointerId)
  localStorage.setItem('tako.flowDock.width', String(dockWidth.value))
}
function resetFdWidth() {
  dockWidth.value = 0
  localStorage.removeItem('tako.flowDock.width')
}

const statusLabels: Record<FlowListItem['status'], string> = {
  queued: '排队中', running: '运行中', settling: '收尾中', waiting_user: '等你处理',
  handed_off: '已接手', succeeded: '已完成', stopping: '清理中', stopped: '已放弃',
}
const publishLabels: Record<string, string> = { published: '已发布', blocked: '发布受阻', pending: '待发布', publishing: '发布中' }
</script>

<template>
  <div v-if="hasSurface" class="flow-dock" :class="{ collapsed: !dockOpen }" :style="dockStyle">
    <div
      class="fd-grip"
      role="separator"
      aria-orientation="vertical"
      aria-label="拖动调整 Flow 面板宽度，双击恢复默认"
      title="向左拖变宽，双击恢复默认"
      @pointerdown="onFdGripDown"
      @pointermove="onFdGripMove"
      @pointerup="onFdGripUp"
      @pointercancel="onFdGripUp"
      @dblclick="resetFdWidth"
    />
    <header class="fd-head">
      <button v-if="openFlowId" type="button" class="fd-back" @click="closeDetail">← 返回</button>
      <span class="fd-title">{{ openFlowId ? 'Dynamic Workflow' : 'Flow' }}</span>
      <button type="button" class="fd-fold" aria-label="收起 Flow 面板" aria-expanded="true" @click="setDockOpen(false)">›</button>
    </header>

    <div v-if="!openFlowId" class="flow-cards">
      <div v-if="listError" class="flow-list-error" role="alert">{{ listError }}</div>
      <button v-for="f in flows" :key="f.flowId" type="button" class="flow-card" @click="openFlowId = f.flowId">
        <span class="fc-top">
          <span class="fc-status" :class="`s-${f.status}`">{{ statusLabels[f.status] }}</span>
          <span class="fc-goal">{{ f.goal }}</span>
        </span>
        <span class="fc-meta">
          <span class="fc-phase">{{ f.currentPhase || '—' }}</span>
          <span class="fc-counts">共 {{ f.counts.total }} · 运行 {{ f.counts.running }} · 成功 {{ f.counts.succeeded }} · 失败 {{ f.counts.failed }} · 中断 {{ f.counts.interrupted }} · 取消 {{ f.counts.cancelled }}</span>
          <b v-if="f.counts.attention > 0" class="fc-attention">待处理 {{ f.counts.attention }}</b>
          <span v-if="f.recoveryOf || f.recoveryDepth" class="fc-recovery">恢复链 {{ f.recoveryDepth }}/8 · 链进程 {{ f.chainProcessCount }}</span>
          <span v-if="publishLabels[f.resultPublishStatus]" class="fc-pub" :class="{ blocked: f.resultPublishStatus === 'blocked' }" :title="f.resultPath">
            {{ publishLabels[f.resultPublishStatus] }}
          </span>
        </span>
      </button>
      <div v-if="!flows.length && !listError" class="flow-list-empty">当前会话列表没有 Flow。若你从通知打开了别的会话的详情，请确认已切到来源会话。</div>
    </div>

    <div v-else class="flow-panel">
      <div class="fp-head">
        <button type="button" class="fp-close" @click="closeDetail">← 关闭</button>
        <span class="fp-title">Dynamic Workflow</span>
      </div>
      <FlowView
        :key="openFlowId"
        :flow-id="openFlowId"
        :can-write="canWrite"
        @open-file="(p: string) => emit('open-file', p)"
        @open-flow="(id: string) => emit('open-flow', id)"
        @goto-recovery="onGotoRecovery"
        @open-task="(id: string) => emit('open-task', id)"
        @new-flow="(goal: string, sid: string) => emit('new-flow', goal, sid)"
      />
    </div>

    <div class="fd-rail" role="group" aria-label="Flow 入口">
      <button type="button" class="fd-rail-item" @click="setDockOpen(true)">
        <span class="fd-rail-title">Flow</span>
        <span v-if="activeCount" class="fd-rail-count">{{ activeCount }}</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.flow-dock { position: relative; min-width: 0; min-height: 0; }
.flow-cards { display: flex; flex-direction: column; gap: 6px; }
.flow-card { display: flex; flex-direction: column; gap: 5px; align-items: stretch; text-align: left; width: 100%;
  border: 1px solid var(--tako-border, #d8dee6); border-radius: 10px; padding: 9px 10px; background: #fff; cursor: pointer; }
.flow-card:hover { background: var(--hover, rgba(0, 0, 0, 0.025)); }
.fc-top { display: flex; gap: 8px; align-items: flex-start; }
.fc-status { font-size: 11px; padding: 1px 8px; border-radius: 9px; background: #eef; min-width: 62px; text-align: center; flex: none; margin-top: 2px; }
.s-queued, .s-running { background: #e6f0ff; } .s-settling { background: #eef; }
.s-waiting_user { background: #fff3d6; color: #963; } .s-stopping { background: #ffe9e0; color: #a51; }
.s-succeeded { background: #e6f7e6; } .s-handed_off { background: #ede9fe; color: #6941c6; } .s-stopped { background: #eee; color: #666; }
.fc-goal { flex: 1; min-width: 0; overflow-wrap: anywhere; }
.fc-meta { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.fc-phase, .fc-counts, .fc-recovery { color: var(--tako-muted, #777); font-size: 12px; }
.fc-attention { color: #963; font-size: 12px; }
.fc-pub { font-size: 11px; padding: 0 8px; border-radius: 9px; background: #eef; color: #555; }
.fc-pub.blocked { background: #fde8e8; color: #a22; }
.flow-list-error, .flow-list-empty { padding: 10px; color: var(--tako-muted, #888); font-size: 12px; }
.flow-list-error { color: #a22; }
.flow-panel { position: fixed; inset: 0; background: #fff; z-index: 50; display: flex; flex-direction: column; }
.fp-head { display: flex; align-items: center; gap: 10px; padding: 8px 12px; border-bottom: 1px solid var(--tako-border, #d8dee6); }
.fp-close { border: none; background: transparent; cursor: pointer; font-size: 14px; }
.fp-title { font-weight: 600; }
.flow-panel :deep(.flow-view) { flex: 1; }

@media (min-width: 861px) {
  .flow-dock { flex: 0 1 auto; min-width: 2.4rem; display: flex; flex-direction: column;
    width: var(--fd-w, clamp(20rem, 28vw, 34rem)); background: var(--bg, #fff); border-left: 1px solid var(--line, #e3e8ef); }
  .flow-dock.collapsed { width: 2.4rem; }
  .fd-grip { position: absolute; left: -3px; top: 0; bottom: 0; width: 7px; cursor: col-resize; z-index: 5; touch-action: none; }
  .fd-grip:hover, .fd-grip:active { background: var(--hover, rgba(0, 0, 0, 0.05)); }
  .fd-head { flex: none; display: flex; align-items: center; gap: 8px; padding: 0.55rem 0.75rem; border-bottom: 1px solid var(--line, #e3e8ef); }
  .fd-back { border: 0; background: none; color: var(--muted, #777); font: inherit; font-size: 13px; cursor: pointer; padding: 0.1rem 0.2rem; }
  .fd-title { margin-right: auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 600; }
  .fd-fold { border: 0; background: none; color: var(--muted, #888); font-size: 15px; cursor: pointer; padding: 0.1rem 0.3rem; }
  .flow-cards { flex: 1; min-height: 0; overflow-y: auto; padding: 8px; }
  .flow-panel { position: static; inset: auto; z-index: auto; flex: 1; min-height: 0; background: none; }
  .fp-head { display: none; }
  .fd-rail { display: none; height: 100%; width: 100%; flex-direction: column; align-items: center; gap: 0.4rem; padding: 0.85rem 0; }
  .flow-dock.collapsed .fd-grip, .flow-dock.collapsed .fd-head, .flow-dock.collapsed .flow-cards, .flow-dock.collapsed .flow-panel { display: none; }
  .flow-dock.collapsed .fd-rail { display: flex; }
  .fd-rail-item { border: 0; background: none; color: var(--muted, #888); font: inherit; display: flex; flex-direction: column;
    align-items: center; gap: 0.25rem; padding: 0.3rem 0; cursor: pointer; writing-mode: vertical-rl; }
  .fd-rail-item:hover { color: var(--ink, #222); background: var(--hover, rgba(0, 0, 0, 0.05)); }
  .fd-rail-title { font-size: var(--text-xs, 12px); letter-spacing: 0.08em; }
  .fd-rail-count { font-size: 0.7rem; color: var(--warn, #b45309); font-weight: 600; }
}
@media (max-width: 860px) {
  .fd-grip, .fd-head, .fd-rail { display: none; }
  .flow-dock, .flow-dock.collapsed { width: 100%; }
  .flow-dock.collapsed .flow-cards { display: flex; }
  .flow-cards { padding-bottom: 12px; }
}
</style>
