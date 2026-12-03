<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  ApiError,
  getDialogueRetrievalProject,
  getDialogueRetrievalStatus,
  listSessions,
  queryDialogueRetrieval,
  searchDialogueChunks,
  type DialogueChunksResult,
  type DialogueQueryResult,
  type DialogueRetrievalProject,
  type DialogueRetrievalStatus,
} from './api'

const props = defineProps<{ workspaceId: string }>()
const workspaceId = computed(() => props.workspaceId)
const project = ref<DialogueRetrievalProject | null>(null)
const status = ref<DialogueRetrievalStatus | null>(null)
const sessions = ref<Awaited<ReturnType<typeof listSessions>>['sessions']>([])
const statusOpen = ref(false)
const loading = ref(true)
const loadError = ref('')
const query = ref('')
const sessionId = ref('')
const limit = ref(10)
const offset = ref(0)
const tab = ref<'lexical' | 'vector' | 'chunks'>('chunks')
const running = ref(false)
const runError = ref('')
const hybridResult = ref<DialogueQueryResult | null>(null)
const chunkResult = ref<DialogueChunksResult | null>(null)
const copied = ref('')
let loadSeq = 0
let runSeq = 0
let queryController: AbortController | null = null

const hybrid = computed(() => status.value?.mode === 'hybrid')
const browsing = computed(() => !query.value.trim())
const unavailable = computed(() => !workspaceId.value)
const hasPrevious = computed(() => offset.value > 0)
const hasNext = computed(() => !!chunkResult.value && offset.value + limit.value < chunkResult.value.total)
const pageStart = computed(() => chunkResult.value?.items.length ? offset.value + 1 : 0)
const pageEnd = computed(() => chunkResult.value?.items.length ? offset.value + chunkResult.value.items.length : 0)
const statusAbnormal = computed(() => {
  if (!status.value) return true
  if (status.value.mode !== 'hybrid') return false
  return !status.value.pointer || !status.value.lexical?.healthy || !status.value.vector?.healthy ||
    status.value.coverage.failed > 0 || status.value.coverage.consumerLag < 0
})
const statusLabel = computed(() => {
  if (!status.value) return '状态异常'
  if (status.value.mode !== 'hybrid') return 'PG 检索'
  return statusAbnormal.value ? '状态异常' : '运行正常'
})

async function load() {
  const seq = ++loadSeq
  loading.value = true
  loadError.value = ''
  if (!workspaceId.value) {
    loadError.value = '缺少 workspaceId，请从项目右键菜单重新打开。'
    loading.value = false
    return
  }
  const results = await Promise.allSettled([
    getDialogueRetrievalProject(workspaceId.value),
    getDialogueRetrievalStatus(),
    listSessions(workspaceId.value),
  ])
  if (seq !== loadSeq) return
  if (results[0].status === 'fulfilled') project.value = results[0].value
  if (results[1].status === 'fulfilled') status.value = results[1].value
  if (results[2].status === 'fulfilled') sessions.value = results[2].value.sessions
  const failed = results.find((r) => r.status === 'rejected')
  if (failed?.status === 'rejected') {
    loadError.value = failed.reason instanceof ApiError ? failed.reason.message : '诊断信息加载失败'
  }
  loading.value = false
}

async function refreshStatus() {
  try {
    status.value = await getDialogueRetrievalStatus()
    loadError.value = ''
  } catch (e) {
    status.value = null
    loadError.value = e instanceof ApiError ? e.message : '状态加载失败'
  }
}

async function run() {
  if (!workspaceId.value || running.value) return
  const seq = ++runSeq
  queryController?.abort()
  const controller = new AbortController()
  queryController = controller
  const text = query.value.trim()
  running.value = true
  runError.value = ''
  hybridResult.value = null
  chunkResult.value = null
  const requests: Promise<void>[] = [
    searchDialogueChunks({
      workspaceId: workspaceId.value,
      q: text,
      sessionId: sessionId.value || undefined,
      limit: limit.value,
      offset: offset.value,
      signal: controller.signal,
    }).then((result) => {
      if (seq === runSeq) chunkResult.value = result
    }),
  ]
  // 空查询也发 query 端点（后端空 query = 浏览模式，三路同尺出内容；不再强切 PG tab）。
  if (hybrid.value) {
    requests.push(queryDialogueRetrieval({
      query: text,
      workspaceId: workspaceId.value,
      sessionId: sessionId.value || undefined,
      limit: limit.value,
      signal: controller.signal,
    }).then((result) => {
      if (seq === runSeq) hybridResult.value = result
    }))
  }
  const settled = await Promise.allSettled(requests)
  if (seq !== runSeq) return
  const failed = settled.find((r) => r.status === 'rejected')
  if (failed?.status === 'rejected') {
    runError.value = failed.reason instanceof ApiError ? failed.reason.message : '查询失败'
  }
  running.value = false
  queryController = null
}

function resetPage() {
  ++runSeq
  queryController?.abort()
  queryController = null
  running.value = false
  offset.value = 0
  hybridResult.value = null
  chunkResult.value = null
  runError.value = ''
}

function previousPage() {
  if (!hasPrevious.value || running.value) return
  offset.value = Math.max(0, offset.value - limit.value)
  run()
}

function nextPage() {
  if (!hasNext.value || running.value) return
  offset.value += limit.value
  run()
}

async function copyPath(key: 'containerDir' | 'contentDir' | 'runtimeDir') {
  const value = project.value?.[key]
  if (!value) return
  try {
    await navigator.clipboard.writeText(value)
    copied.value = key
    window.setTimeout(() => { if (copied.value === key) copied.value = '' }, 1500)
  } catch {
    copied.value = ''
  }
}

function formatTime(value: string | null) {
  return value ? new Date(value).toLocaleString() : '—'
}

onMounted(async () => {
  await load()
  await run()
})

watch(() => props.workspaceId, async () => {
  resetPage()
  await load()
  await run()
})

onBeforeUnmount(() => {
  ++runSeq
  queryController?.abort()
})
</script>

<template>
  <main class="diagnostic-page">
    <header class="page-head">
      <div>
        <p class="eyebrow">DEV · DIALOGUE RETRIEVAL</p>
        <h1>对话检索诊断</h1>
        <p class="subtitle">查看当前项目的检索状态与三路原始命中，不修改索引或记忆。</p>
      </div>
      <button type="button" class="status-summary" :class="{ abnormal: statusAbnormal }" :aria-expanded="statusOpen" @click="statusOpen = !statusOpen">
        <span class="status-dot" aria-hidden="true"></span>
        {{ statusLabel }}
        <span class="status-chevron">{{ statusOpen ? '⌃' : '⌄' }}</span>
      </button>
    </header>

    <p v-if="loadError" class="error-banner" role="alert">{{ loadError }}</p>

    <section v-if="statusOpen" class="panel status-details" aria-label="检索状态详情">
      <template v-if="status">
        <div><span>模式</span><strong>{{ status.mode }}</strong></div>
        <div v-if="status.pointer"><span>索引版本</span><strong>{{ status.pointer.indexVersion }}</strong></div>
        <div v-if="status.pointer"><span>ES 索引</span><strong>{{ status.pointer.esIndex }}</strong></div>
        <div v-if="status.pointer"><span>Milvus Collection</span><strong>{{ status.pointer.milvusCollection }}</strong></div>
        <div v-if="status.lexical"><span>ES 健康</span><strong :class="{ bad: !status.lexical.healthy }">{{ status.lexical.healthy ? '健康' : '异常' }}</strong></div>
        <div v-if="status.vector"><span>Milvus 健康</span><strong :class="{ bad: !status.vector.healthy }">{{ status.vector.healthy ? '健康' : '异常' }}</strong></div>
        <div v-if="status.vector"><span>Embedding</span><strong>{{ status.vector.embeddingModel }} · {{ status.vector.dimensions }} 维</strong></div>
        <div><span>任务水位</span><strong>待处理 {{ status.coverage.pending }} · 运行 {{ status.coverage.running }} · 重试 {{ status.coverage.retry }} · 失败 {{ status.coverage.failed }}</strong></div>
        <div><span>消费 Lag</span><strong>{{ status.coverage.consumerLag }}</strong></div>
        <div><span>最老待处理</span><strong>{{ formatTime(status.coverage.oldestPendingAt) }}</strong></div>
      </template>
      <p v-else class="muted">状态暂不可用。</p>
      <button type="button" class="text-button" @click="refreshStatus">刷新状态</button>
    </section>

    <section class="panel paths-panel">
      <div class="section-title">
        <h2>项目路径</h2>
        <span class="muted">当前运行实例的绝对路径</span>
      </div>
      <p v-if="loading" class="muted">加载中…</p>
      <p v-else-if="!project" class="muted">项目路径不可用。</p>
      <div v-else class="path-list">
        <div class="path-row">
          <span>项目容器</span>
          <code>{{ project.containerDir }}</code>
          <button type="button" @click="copyPath('containerDir')">{{ copied === 'containerDir' ? '已复制' : '复制' }}</button>
        </div>
        <div class="path-row">
          <span>用户内容</span>
          <code>{{ project.contentDir }}</code>
          <button type="button" @click="copyPath('contentDir')">{{ copied === 'contentDir' ? '已复制' : '复制' }}</button>
        </div>
        <div class="path-row">
          <span>运行资源</span>
          <code>{{ project.runtimeDir }}</code>
          <button type="button" @click="copyPath('runtimeDir')">{{ copied === 'runtimeDir' ? '已复制' : '复制' }}</button>
        </div>
      </div>
      <p v-if="project && (!project.layoutReady || project.needsMigration)" class="warning">
        项目容器尚未完成布局迁移；路径仅用于定位，读写入口会拒绝未迁移项目。
      </p>
    </section>

    <section class="panel query-panel">
      <div class="section-title">
        <h2>查询</h2>
        <span class="fixed-project">项目固定：{{ project?.name || workspaceId || '未指定' }}</span>
      </div>
      <div class="filters">
        <label class="field query-field">
          <span>查询文本</span>
          <input v-model="query" type="search" placeholder="留空按时间浏览全部原文块" @input="resetPage" @keydown.enter="run" />
        </label>
        <label class="field">
          <span>会话</span>
          <select v-model="sessionId" @change="resetPage">
            <option value="">全部会话</option>
            <option v-for="session in sessions" :key="session.id" :value="session.id">{{ session.title || session.id }}</option>
          </select>
        </label>
        <label class="field limit-field">
          <span>条数</span>
          <select v-model.number="limit" @change="resetPage">
            <option v-for="n in [5, 10, 20]" :key="n" :value="n">{{ n }}</option>
          </select>
        </label>
        <button type="button" class="primary" :disabled="running || unavailable" @click="run">
          {{ running ? '查询中…' : browsing ? '刷新列表' : '查询' }}
        </button>
      </div>
      <p v-if="browsing" class="notice">查询文本留空时，三路都按对话完成时间倒序浏览最近入库；ES 与 Milvus 浏览不分页。</p>
      <p v-if="!hybrid && status" class="notice">当前为 PG 检索模式，ES 与 Milvus 两臂不可用；仍可查询 PG 原文块。</p>
      <p v-if="loadError" class="notice">{{ loadError }}</p>
    </section>

    <section class="results-panel">
      <div class="tabs" role="tablist" aria-label="检索结果来源">
        <button id="tab-es" type="button" role="tab" :aria-selected="tab === 'lexical'" :class="{ active: tab === 'lexical' }" :disabled="!hybrid" @click="tab = 'lexical'">ES 词法</button>
        <button id="tab-milvus" type="button" role="tab" :aria-selected="tab === 'vector'" :class="{ active: tab === 'vector' }" :disabled="!hybrid" @click="tab = 'vector'">Milvus 语义</button>
        <button id="tab-pg" type="button" role="tab" :aria-selected="tab === 'chunks'" :class="{ active: tab === 'chunks' }" @click="tab = 'chunks'">PG 原文块</button>
      </div>

      <div v-if="runError" class="error-banner" role="alert">{{ runError }}</div>
      <div v-if="running" class="empty">正在并行查询…</div>
      <div v-else-if="tab !== 'chunks' && !hybrid" class="empty">当前未启用 hybrid，这一路不可用。</div>
      <div v-else-if="tab === 'lexical' && !hybridResult" class="empty">输入查询文本后查看 ES 原始命中。</div>
      <div v-else-if="tab === 'vector' && !hybridResult" class="empty">输入查询文本后查看 Milvus 原始命中。</div>
      <div v-else-if="tab === 'chunks' && !chunkResult" class="empty">{{ browsing ? '暂无原文块' : '点击查询后查看 PG 原文块。' }}</div>
      <div v-else-if="tab === 'lexical' && hybridResult" class="result-list">
        <p v-if="hybridResult.binding === 'stale'" class="warning">索引指针已切换，当前实例尚未重绑；这不是零命中。</p>
        <p v-if="!hybridResult.lexical.length" class="empty">0 条命中</p>
        <article v-for="hit in hybridResult.lexical" :key="hit.runId" class="hit">
          <div class="hit-meta"><strong>{{ hit.runId }}</strong><span>{{ browsing ? '最近入库' : `BM25 ${hit.score.toFixed(6)}` }}</span></div>
          <p class="hit-ids">sessionId: {{ hit.sessionId || '—' }} · 来源时间：{{ formatTime(hit.finishedAt) }} · 索引时间：{{ formatTime(hit.indexedAt) }}</p>
          <pre>{{ hit.passage }}</pre>
        </article>
      </div>
      <div v-else-if="tab === 'vector' && hybridResult" class="result-list">
        <p v-if="hybridResult.binding === 'stale'" class="warning">索引指针已切换，当前实例尚未重绑；这不是零命中。</p>
        <p v-if="!hybridResult.vector.length" class="empty">0 条命中</p>
        <article v-for="hit in hybridResult.vector" :key="hit.runId" class="hit">
          <div class="hit-meta"><strong>{{ hit.runId }}</strong><span>{{ browsing ? '最近入库' : `COSINE ${hit.score.toFixed(6)}` }}</span></div>
          <p class="hit-ids">sessionId: {{ hit.sessionId || '—' }} · 来源时间：{{ formatTime(hit.finishedAt) }} · 索引时间：{{ formatTime(hit.indexedAt) }}</p>
          <pre>{{ hit.passage }}</pre>
        </article>
      </div>
      <div v-else-if="tab === 'chunks' && chunkResult" class="result-list">
        <p class="result-count">共 {{ chunkResult.total }} 条，显示 {{ pageStart }}–{{ pageEnd }} 条<span v-if="browsing"> · 按完成时间倒序</span></p>
        <p v-if="!chunkResult.items.length" class="empty">0 条命中</p>
        <article v-for="hit in chunkResult.items" :key="hit.runId" class="hit">
          <div class="hit-meta"><strong>{{ hit.runId }}</strong><span>{{ hit.runes }} rune<span v-if="hit.truncated"> · 已截断</span></span></div>
          <p class="hit-ids">sessionId: {{ hit.sessionId || '—' }} · 来源时间：{{ formatTime(hit.finishedAt) }} · 索引时间：{{ formatTime(hit.indexedAt) }}</p>
          <pre>{{ hit.passage }}</pre>
        </article>
        <div v-if="browsing" class="pagination">
          <button type="button" :disabled="running || !hasPrevious" @click="previousPage">上一页</button>
          <span>第 {{ Math.floor(offset / limit) + 1 }} 页</span>
          <button type="button" :disabled="running || !hasNext" @click="nextPage">下一页</button>
        </div>
      </div>
    </section>
  </main>
</template>

<style scoped>
.diagnostic-page {
  height: 100%;
  overflow: auto;
  padding: 2rem clamp(1rem, 4vw, 3.5rem) 4rem;
  background: var(--bg);
  color: var(--ink);
}
.page-head, .panel, .results-panel { width: min(100%, 76rem); margin-inline: auto; }
.page-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 1rem; margin-bottom: 1.25rem; }
.eyebrow { margin: 0 0 .4rem; color: var(--accent-ink); font-size: var(--text-xs); letter-spacing: .12em; }
h1 { margin: 0; font-size: clamp(1.6rem, 3vw, 2.2rem); }
h2 { margin: 0; font-size: 1rem; }
.subtitle { margin: .55rem 0 0; color: var(--muted); }
.status-summary { display: flex; align-items: center; gap: .5rem; border: 1px solid var(--line-strong); border-radius: 999px; padding: .55rem .8rem; background: var(--bg-raised); color: var(--ink); white-space: nowrap; }
.status-summary.abnormal { color: var(--danger); border-color: var(--danger); background: var(--danger-soft); }
.status-dot { width: .5rem; height: .5rem; border-radius: 50%; background: currentColor; }
.status-chevron { margin-left: .25rem; }
.panel, .results-panel { border: 1px solid var(--line); border-radius: 14px; background: var(--bg-raised); }
.panel { padding: 1.1rem 1.25rem; margin-bottom: 1rem; }
.section-title { display: flex; align-items: baseline; justify-content: space-between; gap: 1rem; margin-bottom: .9rem; }
.muted { color: var(--muted); font-size: var(--text-sm); }
.path-list { display: grid; gap: .55rem; }
.path-row { display: grid; grid-template-columns: 5rem minmax(0, 1fr) auto; align-items: center; gap: .75rem; padding: .6rem .7rem; border: 1px solid var(--line); border-radius: 9px; }
.path-row > span { color: var(--muted); font-size: var(--text-sm); }
.path-row code { overflow-wrap: anywhere; font-size: .82rem; }
.path-row button, .text-button { border: 0; background: transparent; color: var(--accent-ink); cursor: pointer; }
.fixed-project { color: var(--muted); font-size: var(--text-sm); overflow-wrap: anywhere; text-align: right; }
.filters { display: grid; grid-template-columns: minmax(16rem, 1fr) minmax(12rem, .55fr) 5rem auto; gap: .75rem; align-items: end; }
.field { display: grid; gap: .35rem; min-width: 0; }
.field > span { color: var(--muted); font-size: var(--text-xs); }
input, select { width: 100%; min-width: 0; border: 1px solid var(--line-strong); border-radius: 8px; padding: .6rem .65rem; background: var(--bg); color: var(--ink); }
.primary { border: 0; border-radius: 8px; padding: .65rem 1.1rem; background: var(--accent); color: var(--on-ink); cursor: pointer; }
button:disabled { opacity: .5; cursor: not-allowed; }
.notice, .warning { font-size: var(--text-sm); line-height: 1.5; }
.notice { color: var(--muted); margin: .8rem 0 0; }
.warning { color: var(--danger); margin: .8rem 0 0; }
.error-banner { width: min(100%, 76rem); box-sizing: border-box; margin: 0 auto 1rem; border: 1px solid var(--danger); border-radius: 9px; padding: .7rem .85rem; background: var(--danger-soft); color: var(--danger); }
.status-details { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .7rem 1.5rem; }
.status-details > div { display: grid; grid-template-columns: 8rem minmax(0, 1fr); gap: .75rem; font-size: var(--text-sm); }
.status-details span { color: var(--muted); }
.status-details strong { overflow-wrap: anywhere; font-weight: 500; }
.bad { color: var(--danger); }
.status-details .text-button { justify-self: start; padding: 0; }
.results-panel { overflow: hidden; }
.tabs { display: flex; border-bottom: 1px solid var(--line); }
.tabs button { flex: 1; border: 0; border-right: 1px solid var(--line); padding: .85rem 1rem; background: transparent; color: var(--muted); cursor: pointer; }
.tabs button:last-child { border-right: 0; }
.tabs button.active { background: var(--accent-soft); color: var(--accent-ink); box-shadow: inset 0 -2px var(--accent); }
.result-list, .empty { padding: 1.1rem 1.25rem; }
.empty { color: var(--muted); text-align: center; padding-block: 3rem; }
.result-count { margin: 0 0 .8rem; color: var(--muted); font-size: var(--text-sm); }
.pagination { display: flex; justify-content: center; align-items: center; gap: 1rem; margin-top: 1rem; color: var(--muted); font-size: var(--text-sm); }
.pagination button { border: 1px solid var(--line-strong); border-radius: 8px; padding: .45rem .8rem; background: var(--bg); color: var(--ink); cursor: pointer; }
.hit { border: 1px solid var(--line); border-radius: 10px; padding: .85rem; margin-bottom: .75rem; }
.hit:last-child { margin-bottom: 0; }
.hit-meta, .hit-ids { display: flex; justify-content: space-between; gap: 1rem; }
.hit-meta { font-size: .86rem; }
.hit-meta span { color: var(--accent-ink); white-space: nowrap; }
.hit-ids { margin: .35rem 0 .65rem; color: var(--muted); font-size: .75rem; }
pre { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; font: inherit; font-size: .86rem; line-height: 1.65; }
@media (max-width: 900px) {
  .filters { grid-template-columns: 1fr 1fr; }
  .query-field { grid-column: 1 / -1; }
  .status-details { grid-template-columns: 1fr; }
}
@media (max-width: 620px) {
  .diagnostic-page { padding: 1rem .75rem 3rem; }
  .page-head { flex-direction: column; }
  .section-title, .path-row, .hit-meta, .hit-ids { align-items: flex-start; flex-direction: column; gap: .35rem; }
  .path-row { grid-template-columns: 1fr auto; }
  .path-row code { grid-column: 1 / -1; grid-row: 2; }
  .filters { grid-template-columns: 1fr; }
  .query-field { grid-column: auto; }
  .fixed-project { text-align: left; }
  .status-details > div { grid-template-columns: 1fr; gap: .2rem; }
}
</style>
