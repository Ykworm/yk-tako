<script lang="ts">
// 供 App 接入的公开接口。named export 的轻量条目放在父会话输入区，不单独拉列表。
import { defineComponent, h } from 'vue'

export interface FlowNotificationsProps {
  sessionId?: string
  workspaceId?: string
  open?: boolean
  canWrite?: boolean
}

export interface FlowNotificationsEmits {
  (e: 'update:open', value: boolean): void
  // open-flow 只给「继任 Flow」等明确要跳另一条 Flow 的入口（父组件只钉详情）。
  (e: 'open-flow', flowId: string): void
  // open-flow-session 是标题／「查看 Flow」的统一入口：先解析来源会话再切过去，
  // 与「去来源会话」同切会话、钉详情，但不代发恢复种子（成功通知更不能触发恢复轮）。
  (e: 'open-flow-session', flowId: string, sessionId: string): void
  // goto-recovery 统一入口：跳来源会话，空闲时由父组件代发指针种子触发恢复轮（doc/92 §6.2）。
  (e: 'goto-recovery', flowId: string, sessionId: string): void
  (e: 'open-task', taskId: string): void
  (e: 'waiting-change', items: FlowWaitingNoticeItem[]): void
}

export interface FlowWaitingNoticeItem {
  flowId: string
  title: string
  sessionId: string
}

export const FlowWaitingNotice = defineComponent({
  name: 'FlowWaitingNotice',
  props: {
    flowId: { type: String, required: true },
    title: { type: String, required: true },
    sessionId: { type: String, required: true },
  },
  emits: { 'goto-recovery': (flowId: string, sessionId: string) => true },
  setup(props, { emit }) {
    return () => h('button', {
      type: 'button',
      class: 'flow-waiting-notice',
      title: `去来源会话处理：${props.title}`,
      onClick: () => emit('goto-recovery', props.flowId, props.sessionId),
    }, [
      h('span', { class: 'flow-waiting-notice-dot', 'aria-hidden': 'true' }),
      h('span', { class: 'flow-waiting-notice-text' }, 'Flow 停住了，去处理'),
      h('span', { class: 'flow-waiting-notice-flow' }, props.flowId),
    ])
  },
})
</script>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import {
  dismissFlowNotification,
  getFlow,
  listFlowNotifications,
  type FlowNotification,
} from './flowApi'
import { onEventStreamOpen, onMutation } from './mutation'
import { ApiError } from './api'

const props = defineProps<FlowNotificationsProps>()
const emit = defineEmits<FlowNotificationsEmits>()

const items = ref<FlowNotification[]>([])
const pendingCount = ref(0)
const nextCursor = ref('')
const loading = ref(false)
const error = ref('')
const actionError = ref('')
const dismissing = ref('')
const sources = ref<Record<string, { sessionId: string; workspaceId: string }>>({})
let timer: ReturnType<typeof setInterval> | null = null
let debounceTimer: ReturnType<typeof setTimeout> | null = null
let stopMutation: (() => void) | null = null
let stopStreamOpen: (() => void) | null = null
let requestVersion = 0

const kindLabels = {
  flow_waiting: '停住了，等你回会话处理或放弃',
  flow_succeeded: '已完成',
} as const
const statusLabels = { pending: '待查看', resolved: '已接手/已放弃', dismissed: '已关闭' } as const

function message(e: unknown, fallback: string): string {
  return e instanceof ApiError ? e.message : fallback
}

async function loadSources(notifications: FlowNotification[], version: number) {
  const waitingIds = notifications
    .filter((n) => n.kind === 'flow_waiting' && n.status === 'pending')
    .map((n) => n.flowId)
  const loaded = await Promise.all(waitingIds.map(async (flowId) => {
    try {
      const flow = await getFlow(flowId)
      return [flowId, { sessionId: flow.sourceSessionId, workspaceId: flow.workspaceId }] as const
    } catch {
      return null
    }
  }))
  if (version !== requestVersion) return
  const next: Record<string, { sessionId: string; workspaceId: string }> = {}
  for (const entry of loaded) if (entry) next[entry[0]] = entry[1]
  sources.value = next
}

// 展开时按游标取完全部页。面板压在视口内（app 壳 html/body overflow:hidden，
// 页面本身不滚动，固定面板不自带滚动就会产生够不着的死区）：列表超出视口时内部滚动。
async function reload(full = props.open === true) {
  const version = ++requestVersion
  loading.value = true
  error.value = ''
  const collected: FlowNotification[] = []
  const seen = new Set<string>()
  let cursor = ''
  try {
    do {
      const page = await listFlowNotifications(cursor || undefined, 200)
      if (version !== requestVersion) return
      collected.push(...page.items)
      pendingCount.value = page.pendingCount
      cursor = page.nextCursor
      if (cursor && (seen.has(cursor) || seen.size >= 50)) throw new Error('invalid_notification_cursor')
      if (cursor) seen.add(cursor)
    } while (full && cursor)
    items.value = collected
    nextCursor.value = cursor
    await loadSources(collected, version)
  } catch (e) {
    if (version !== requestVersion) return
    error.value = message(e, 'Flow 通知拉取失败')
  } finally {
    if (version === requestVersion) loading.value = false
  }
}

function scheduleReload() {
  if (debounceTimer) clearTimeout(debounceTimer)
  debounceTimer = setTimeout(() => {
    debounceTimer = null
    void reload(true)
  }, 120)
}

async function dismiss(notification: FlowNotification) {
  if (notification.status !== 'pending' || dismissing.value) return
  dismissing.value = notification.notificationId
  actionError.value = ''
  try {
    await dismissFlowNotification(notification.notificationId)
    // dismiss 只改变通知，不改变 Flow；重拉后角标以服务端 pendingCount 为准。
    await reload()
  } catch (e) {
    actionError.value = message(e, '关闭通知失败')
  } finally {
    dismissing.value = ''
  }
}

async function openSourceSession(notification: FlowNotification) {
  if (notification.kind !== 'flow_waiting' || notification.status !== 'pending') return
  actionError.value = ''
  try {
    const known = sources.value[notification.flowId]
    const flow = known ? null : await getFlow(notification.flowId)
    const sessionId = known?.sessionId ?? flow?.sourceSessionId ?? ''
    if (!sessionId) throw new Error('source_session_missing')
    // 跳来源会话（统一入口，父组件空闲时代发指针种子）；不 dismiss、不销账。
    emit('goto-recovery', notification.flowId, sessionId)
  } catch (e) {
    actionError.value = message(e, '来源会话拉取失败')
  }
}

// 标题与「查看 Flow」：先解析来源会话，再交给父组件切会话并钉详情（不再裸开详情——
// 列表按当前 sessionId 过滤，不切会话时点返回会看到空列表）。解析失败退回只钉详情。
async function openFlowInSourceSession(notification: FlowNotification) {
  actionError.value = ''
  try {
    const known = sources.value[notification.flowId]
    const flow = known ? null : await getFlow(notification.flowId)
    const sessionId = known?.sessionId ?? flow?.sourceSessionId ?? ''
    emit('open-flow-session', notification.flowId, sessionId)
  } catch (e) {
    actionError.value = message(e, '来源会话拉取失败')
    emit('open-flow-session', notification.flowId, '')
  }
}

function toggleOpen() {
  emit('update:open', !props.open)
}

const waitingNotice = computed(() => {
  const sid = props.sessionId
  if (!sid) return []
  return items.value
    .filter((n) => n.kind === 'flow_waiting' && n.status === 'pending' && sources.value[n.flowId]?.sessionId === sid)
    .filter((n) => !props.workspaceId || sources.value[n.flowId]?.workspaceId === props.workspaceId)
    .map((n) => ({ flowId: n.flowId, title: n.title, sessionId: sid }))
})
watch(waitingNotice, (value) => emit('waiting-change', value), { immediate: true, deep: true })
watch(() => props.sessionId, () => emit('waiting-change', waitingNotice.value))
watch(() => props.open, (open) => { if (open) void reload(true) })

function fmtTime(value: string): string {
  return value.replace('T', ' ').slice(0, 16)
}

onMounted(() => {
  void reload(true)
  timer = setInterval(() => void reload(), 10000)
  stopMutation = onMutation((evt) => {
    if (evt.type === 'flow_notifications_changed' || evt.type === 'flows_changed') scheduleReload()
  })
  stopStreamOpen = onEventStreamOpen(scheduleReload)
  window.addEventListener('focus', scheduleReload)
})
onUnmounted(() => {
  if (timer) clearInterval(timer)
  if (debounceTimer) clearTimeout(debounceTimer)
  stopMutation?.()
  stopStreamOpen?.()
  window.removeEventListener('focus', scheduleReload)
  requestVersion++
  emit('waiting-change', [])
})
</script>

<template>
  <div class="flow-notifications">
    <button
      type="button"
      class="fn-bell"
      :class="{ on: props.open === true }"
      aria-label="Flow 通知"
      :aria-expanded="props.open === true"
      :aria-controls="props.open ? 'flow-notifications-panel' : undefined"
      @click="toggleOpen"
    >
      <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
        <path d="M4 14V9a6 6 0 0 1 12 0v5l1.5 2H2.5L4 14Z" />
        <path d="M8 18h4" />
      </svg>
      <span class="fn-label">Flow 通知</span>
      <span v-if="pendingCount > 0" class="fn-badge" data-testid="flow-notification-count">{{ pendingCount > 99 ? '99+' : pendingCount }}</span>
    </button>

    <section v-if="props.open" id="flow-notifications-panel" class="fn-panel" aria-label="Flow 通知列表">
      <header class="fn-head">
        <div>
          <b>Flow 通知</b>
          <span>待查看 {{ pendingCount }}</span>
        </div>
        <button type="button" class="fn-close" aria-label="关闭 Flow 通知" @click="toggleOpen">×</button>
      </header>
      <div v-if="error" class="fn-error" role="alert">{{ error }}</div>
      <div v-if="actionError" class="fn-error" role="alert">{{ actionError }}</div>
      <div v-if="loading && !items.length" class="fn-empty">正在加载通知…</div>
      <div v-else-if="!items.length" class="fn-empty">没有 Flow 通知。</div>
      <div class="fn-list">
        <article v-for="item in items" :key="item.notificationId" class="fn-item" :class="`fn-${item.status}`">
          <div class="fn-item-head">
            <span class="fn-kind" :class="`fn-kind-${item.kind}`">{{ kindLabels[item.kind] }}</span>
            <span class="fn-status">{{ statusLabels[item.status] }}</span>
          </div>
          <button type="button" class="fn-title" @click="openFlowInSourceSession(item)">{{ item.title }}</button>
          <div class="fn-meta">
            <span>{{ fmtTime(item.createdAt) }}</span>
            <span>{{ item.flowId }}</span>
            <span v-if="item.status === 'resolved'">销账 {{ fmtTime(item.resolvedAt || item.updatedAt) }}</span>
          </div>
          <div class="fn-links">
            <button type="button" @click="openFlowInSourceSession(item)">查看 Flow</button>
            <button v-if="item.kind === 'flow_waiting' && item.status === 'pending'" type="button" @click="openSourceSession(item)">去来源会话</button>
            <button v-if="item.relatedFlowId" type="button" @click="emit('open-flow', item.relatedFlowId)">继任 Flow {{ item.relatedFlowId }}</button>
            <button v-if="item.taskId" type="button" @click="emit('open-task', item.taskId)">关联 Task {{ item.taskId }}</button>
            <button
              v-if="item.status === 'pending' && props.canWrite !== false"
              type="button"
              class="fn-dismiss"
              :disabled="dismissing === item.notificationId"
              @click="dismiss(item)"
            >{{ dismissing === item.notificationId ? '关闭中…' : '关闭' }}</button>
          </div>
        </article>
      </div>
      <p class="fn-note">「去会话处理」跳来源会话并触发主 Agent 恢复轮（先解释再问方向）；销账仍只在真正接手或放弃时。</p>
    </section>
  </div>
</template>

<style scoped>
.flow-notifications { position: relative; display: block; width: 100%; }
.fn-bell { display: flex; align-items: center; gap: 0.55rem; width: 100%; height: 32px; border: 0; background: transparent;
  color: var(--ink-soft, #444); border-radius: var(--radius-control, 8px); padding: 0 0.65rem; font-size: var(--text-sm, 0.875rem);
  text-align: left; cursor: pointer; }
.fn-bell:hover:not(.on) { background: var(--hover, rgba(0,0,0,.04)); }
.fn-bell.on { background: var(--accent-soft, #eef3ff); color: var(--accent-ink, #3567d6); }
.fn-bell svg { display: block; width: 1rem; height: 1rem; flex: none; }
.fn-label { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.fn-badge { margin-left: auto; min-width: 1.15rem; height: 1.15rem; padding: 0 0.3rem; border-radius: 999px;
  background: var(--danger, #d92d20); color: #fff; font-size: 10px; line-height: 1.15rem; font-weight: 600; text-align: center; }
.fn-panel { position: fixed; top: 56px; right: 16px; z-index: 80; width: min(560px, calc(100vw - 32px));
  max-height: calc(100dvh - 72px); display: flex; flex-direction: column; overflow: hidden;
  background: #fff; border: 1px solid var(--tako-border, #d8dee6); border-radius: 12px; box-shadow: 0 12px 32px rgba(0,0,0,.14);
  padding: 12px; color: var(--ink, #222); }
.fn-head { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; padding-bottom: 8px; border-bottom: 1px solid var(--line, #e3e8ef); }
.fn-head > div { display: flex; flex-direction: column; gap: 2px; }
.fn-head span { color: var(--muted, #888); font-size: 12px; }
.fn-close { border: 0; background: none; color: var(--muted, #888); font-size: 20px; line-height: 1; cursor: pointer; padding: 0 4px; }
.fn-error { margin-top: 8px; padding: 6px 8px; border-radius: 6px; background: #fef3f2; color: #a22; font-size: 12px; }
.fn-empty { padding: 18px 4px; color: var(--muted, #888); font-size: 13px; text-align: center; }
/* 列表是面板内唯一滚动区：压在 max-height 内，超出才出现滚动条。 */
.fn-list { flex: 1 1 auto; min-height: 0; overflow-y: auto; display: flex; flex-direction: column; gap: 8px; padding-top: 10px; }
.fn-item { display: flex; flex-direction: column; gap: 5px; padding: 9px 10px; border: 1px solid var(--line, #e3e8ef); border-radius: 8px; }
.fn-pending { border-left: 3px solid #f0c36d; }
.fn-resolved, .fn-dismissed { opacity: 0.7; }
.fn-item-head, .fn-meta, .fn-links { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.fn-kind { font-size: 12px; color: #963; }
.fn-kind-flow_succeeded { color: #2a7; }
.fn-status, .fn-meta { color: var(--muted, #888); font-size: 11px; }
.fn-status { margin-left: auto; }
.fn-title { border: 0; background: none; padding: 0; text-align: left; cursor: pointer; font-size: 14px; font-weight: 600; color: inherit; overflow-wrap: anywhere; }
.fn-title:hover { color: var(--tako-accent, #3567d6); }
.fn-meta { overflow-wrap: anywhere; }
.fn-links button { height: 25px; padding: 0 8px; border: 1px solid var(--tako-border, #d8dee6); background: #fff; border-radius: 6px; cursor: pointer; font-size: 11px; }
.fn-links button:hover:not(:disabled) { background: var(--hover, rgba(0,0,0,.04)); }
.fn-links .fn-dismiss { margin-left: auto; color: var(--muted, #777); }
.fn-links button:disabled { opacity: 0.55; }
.fn-note { margin: 10px 2px 0; color: var(--muted, #888); font-size: 11px; line-height: 1.5; }
/* named export 的轻量条目由 App 放在输入区，需要跨组件生效。 */
:global(.flow-waiting-notice) { display: inline-flex; align-items: center; gap: 6px; max-width: 100%; min-height: 26px; padding: 3px 8px;
  border: 1px solid #f0c36d; border-radius: 7px; background: #fff8e0; color: #963; cursor: pointer; font-size: 12px; }
:global(.flow-waiting-notice:hover) { background: #fff3d6; }
:global(.flow-waiting-notice-dot) { width: 6px; height: 6px; flex: none; border-radius: 50%; background: #b54708; }
:global(.flow-waiting-notice-text) { white-space: nowrap; }
:global(.flow-waiting-notice-flow) { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; opacity: 0.75; }
@media (max-width: 860px) {
  .fn-panel { top: 12px; right: 12px; width: calc(100vw - 24px); max-height: calc(100dvh - 24px); }
  .fn-links .fn-dismiss { margin-left: 0; }
}
</style>
