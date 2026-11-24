<script setup lang="ts">
// FlowDock.vue — 会话内 Flow 卡与右侧 Flow 面板的容器（doc/85 §12.2；施工包 §12.2）。
// 桌面（>860px）= 右侧 Dock：默认按比例宽度，左缘拖拽调宽，可收起成窄轨（形态对齐
// ChatDock）；≤860px = 卡片列表 + 全屏 Dialog。两种容器复用同一个 FlowView、同一个
// flowId 定位源，一次只挂载一个活动详情（v-if 控制，不是 CSS 隐藏双份）。
// 宽度与收起状态存 localStorage：只影响这台设备的排版，不改变任何会话/Flow 数据。
// flows_changed 事件 → 重拉列表（mutation.ts；事件不带状态）。
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import FlowView from './FlowView.vue'
import { listWorkspaceFlows, type FlowListItem } from './flowApi'
import { onMutation } from './mutation'
import { readTenant } from './auth'

const props = defineProps<{ workspaceId: string; sessionId: string; canWrite: boolean }>()
const emit = defineEmits<{ (e: 'open-file', path: string): void }>()

const flows = ref<FlowListItem[]>([])
const openFlowId = ref('')
const dockOpen = ref(localStorage.getItem('tako.flowDock') !== '0')
const dockWidth = ref(Number(localStorage.getItem('tako.flowDock.width')) || 0)
let timer: ReturnType<typeof setInterval> | null = null
let unWatch: (() => void) | null = null

const canWrite = computed(() => props.canWrite && readTenant().role !== 'viewer')
const activeCount = computed(
  () => flows.value.filter((f) => !['succeeded', 'failed', 'stopped'].includes(f.status)).length,
)

// 拖拽宽度按当前视口收口，避免把对话挤到不可读；双击恢复 CSS 默认比例。
const FD_MIN = 300
const fdMax = () => Math.max(FD_MIN, Math.min(920, Math.round(window.innerWidth * 0.42)))
const dockStyle = computed(() => {
  if (!dockWidth.value) return undefined
  const w = Math.min(Math.max(dockWidth.value, FD_MIN), fdMax())
  return { '--fd-w': `${w}px` }
})

async function reload() {
  if (!props.workspaceId) return
  // Flow 卡是会话级的：没有打开的会话就不显示任何 Flow。
  // 不带 sessionId 去拉，后端会返回整个 workspace 的 flow——把其他会话的混进来。
  if (!props.sessionId) {
    flows.value = []
    return
  }
  try {
    const d = await listWorkspaceFlows(props.workspaceId, props.sessionId)
    flows.value = d.flows
  } catch {
    /* 列表拉取失败不打断聊天；下一次事件/轮询会再试 */
  }
}

onMounted(() => {
  void reload()
  timer = setInterval(() => { if (flows.value.some((f) => !['succeeded', 'failed', 'stopped'].includes(f.status))) void reload() }, 5000)
  unWatch = onMutation((evt) => {
    if (evt.type === 'flows_changed') void reload()
  })
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
  unWatch?.()
})
watch(() => [props.workspaceId, props.sessionId], () => {
  openFlowId.value = ''
  void reload()
})

function openFlow(id: string) {
  openFlowId.value = id
}

function setDockOpen(v: boolean) {
  dockOpen.value = v
  localStorage.setItem('tako.flowDock', v ? '1' : '0')
}

// 宽度拖动条：与 App.vue composer 手柄同一套 pointer 捕获写法；向左拖变宽。
let fdDrag: { x: number; start: number } | null = null

function onFdGripDown(ev: PointerEvent) {
  ev.preventDefault()
  const el = ev.currentTarget as HTMLElement
  el.setPointerCapture(ev.pointerId)
  const dock = el.closest('.flow-dock') as HTMLElement | null
  const w = dock?.getBoundingClientRect().width
  fdDrag = { x: ev.clientX, start: w ? Math.round(w) : dockWidth.value || 420 }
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
</script>

<template>
  <div v-if="flows.length" class="flow-dock" :class="{ collapsed: !dockOpen }" :style="dockStyle">
    <!-- 宽度拖动条（桌面展开时贴左缘）：向左拖变宽、向右拖变窄，双击恢复默认比例。 -->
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
      <button v-if="openFlowId" type="button" class="fd-back" @click="openFlowId = ''">← 返回</button>
      <span class="fd-title">{{ openFlowId ? 'Dynamic Workflow' : 'Flow' }}</span>
      <button
        type="button"
        class="fd-fold"
        aria-label="收起 Flow 面板"
        aria-expanded="true"
        @click="setDockOpen(false)"
      >›</button>
    </header>

    <div v-if="!openFlowId" class="flow-cards">
      <button v-for="f in flows" :key="f.flowId" class="flow-card" @click="openFlow(f.flowId)">
        <span class="fc-top">
          <span class="fc-status" :class="'s-' + f.status">{{ f.status }}</span>
          <span class="fc-goal">{{ f.goal }}</span>
        </span>
        <!-- 第二行放阶段、计数与结果发布角标（doc/89）：不跟目标文本抢同一行的横向空间。 -->
        <span class="fc-meta">
          <span class="fc-phase">{{ f.currentPhase || '—' }}</span>
          <span class="fc-counts">
            ✓{{ f.counts.succeeded }} · ▶{{ f.counts.running }} · ✗{{ f.counts.failed }}
            <b v-if="f.counts.attention > 0" class="fc-attention">待处理 {{ f.counts.attention }}</b>
          </span>
          <span v-if="f.resultPublishStatus === 'published'" class="fc-pub" :title="f.resultPath">已发布</span>
          <span v-else-if="f.resultPublishStatus === 'blocked'" class="fc-pub blocked">发布受阻</span>
        </span>
      </button>
    </div>

    <!-- 活动详情：一次只挂载一个 FlowView（v-if）；桌面 = Dock 内主体，≤860px = 全屏 Dialog -->
    <div v-else class="flow-panel">
      <div class="fp-head">
        <button class="fp-close" @click="openFlowId = ''">← 关闭</button>
        <span class="fp-title">Dynamic Workflow</span>
      </div>
      <FlowView :key="openFlowId" :flow-id="openFlowId" :can-write="canWrite"
                @open-file="(p: string) => emit('open-file', p)" />
    </div>

    <!-- 窄轨：收起后入口仍在，带活跃 Flow 计数（形态对齐 ChatDock 的 dock-rail）。 -->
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
.flow-card { display: flex; flex-direction: column; gap: 4px; align-items: stretch; text-align: left; width: 100%;
  border: 1px solid var(--tako-border, #d8dee6); border-radius: 10px; padding: 8px 10px;
  background: #fff; cursor: pointer; }
/* 状态徽章与目标首行对齐（flex-start），长目标换行时徽章不飘到垂直居中。 */
.fc-top { display: flex; gap: 8px; align-items: flex-start; }
.fc-status { font-size: 11px; padding: 0 8px; border-radius: 9px; background: #eef; min-width: 62px; text-align: center;
  flex: none; margin-top: 2px; }
.s-succeeded { background: #e6f7e6; } .s-failed { background: #fde8e8; color: #a22; }
.s-running { background: #e6f0ff; } .s-needs_review { background: #fff3d6; color: #963; }
.s-interrupted { background: #ffe9e0; color: #a51; }
.fc-goal { flex: 1; min-width: 0; }
.fc-meta { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.fc-phase { color: var(--tako-muted, #888); font-size: 12px; }
.fc-counts { font-size: 12px; color: var(--tako-muted, #666); }
.fc-attention { color: #963; }
/* 结果发布角标（doc/89）：published 绿、blocked 红，与 fc-status 同款小胶囊。 */
.fc-pub { font-size: 11px; padding: 0 8px; border-radius: 9px; background: #e6f7e6; color: #2a7; }
.fc-pub.blocked { background: #fde8e8; color: #a22; }

/* 面板：≤860px = 全屏 Dialog（独立滚动、关闭后回到卡片）；>860px = Dock 内主体，宽度归 Dock 管。 */
.flow-panel { position: fixed; inset: 0; background: #fff; z-index: 50; display: flex; flex-direction: column; }
.fp-head { display: flex; align-items: center; gap: 10px; padding: 8px 12px; border-bottom: 1px solid var(--tako-border, #d8dee6); }
.fp-close { border: none; background: transparent; cursor: pointer; font-size: 14px; }
.fp-title { font-weight: 600; }
.flow-panel :deep(.flow-view) { flex: 1; }

@media (min-width: 861px) {
  .flow-dock {
    /* 可收缩：对话区有 20rem 下限，三个 dock 挤不下时按宽度比例让位，收起/折叠按钮不会被裁出屏外。 */
    flex: 0 1 auto;
    min-width: 2.4rem;
    display: flex;
    flex-direction: column;
    width: var(--fd-w, clamp(20rem, 28vw, 34rem));
    background: var(--bg, #fff);
    border-left: 1px solid var(--line, #e3e8ef);
  }
  .flow-dock.collapsed { width: 2.4rem; }
  .fd-grip { position: absolute; left: -3px; top: 0; bottom: 0; width: 7px; cursor: col-resize; z-index: 5; }
  .fd-grip:hover, .fd-grip:active { background: var(--hover, rgba(0, 0, 0, 0.05)); }
  .fd-head { flex: none; display: flex; align-items: center; gap: 8px; padding: 0.55rem 0.75rem; border-bottom: 1px solid var(--line, #e3e8ef); }
  .fd-back { border: 0; background: none; color: var(--muted, #777); font: inherit; font-size: 13px; cursor: pointer; padding: 0.1rem 0.2rem; }
  .fd-back:hover { color: var(--ink, #222); }
  .fd-title { margin-right: auto; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 600; }
  .fd-fold { border: 0; background: none; color: var(--muted, #888); font-size: 15px; cursor: pointer; padding: 0.1rem 0.3rem; }
  .fd-fold:hover { color: var(--ink, #222); }
  .flow-cards { flex: 1; min-height: 0; overflow-y: auto; padding: 8px; }
  .flow-panel { position: static; inset: auto; z-index: auto; flex: 1; min-height: 0; background: none; }
  .fp-head { display: none; }
  .fd-rail {
    display: none;
    height: 100%;
    width: 100%;
    flex-direction: column;
    align-items: center;
    gap: 0.4rem;
    padding: 0.85rem 0;
  }
  /* 收起：只留窄轨；详情与卡片列表藏而不卸，展开即回（仍是单个 FlowView 挂载）。 */
  .flow-dock.collapsed .fd-grip,
  .flow-dock.collapsed .fd-head,
  .flow-dock.collapsed .flow-cards,
  .flow-dock.collapsed .flow-panel { display: none; }
  .flow-dock.collapsed .fd-rail { display: flex; }
  /* 窄轨项：与 ChatDock 的 dock-rail 同一形态（竖排字 + 计数），避免两个收起轨一大一小。 */
  .fd-rail-item {
    border: 0;
    background: none;
    color: var(--muted, #888);
    font: inherit;
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 0.25rem;
    padding: 0.3rem 0;
    cursor: pointer;
    writing-mode: vertical-rl;
  }
  .fd-rail-item:hover { color: var(--ink, #222); background: var(--hover, rgba(0, 0, 0, 0.05)); }
  .fd-rail-title { font-size: var(--text-xs, 12px); letter-spacing: 0.08em; }
  .fd-rail-count { font-size: 0.7rem; color: var(--warn, #b45309); font-weight: 600; }
}
@media (max-width: 860px) {
  .fd-grip, .fd-head, .fd-rail { display: none; }
  .flow-dock { width: 100%; }
}
</style>
