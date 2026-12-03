<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch, watchEffect } from 'vue'
import { ApiError, deleteDevMemoryItems, getDialogueRetrievalProject, listDevMemoryItems, type MemoryDiagnosticItem } from './api'
import ConfirmDialog from './ConfirmDialog.vue'

const props = defineProps<{ workspaceId: string }>()
const workspaceId = computed(() => props.workspaceId.trim())
const projectName = ref('')
const layer = ref('all')
const scope = ref('all')
const state = ref('active')
const limit = ref(10)
const offset = ref(0)
const items = ref<MemoryDiagnosticItem[]>([])
const total = ref(0)
const loading = ref(false)
const error = ref('')
const markdownUnavailable = ref(false)
const statusOpen = ref(false)
const selected = ref<MemoryDiagnosticItem | null>(null)
const detail = ref<HTMLDialogElement | null>(null)
// 多选删除（doc/102 §4.1；2026-12-03 用户两次拍定：「做真的 remove」物理删行、「所有状态的都可以删除」）：
// 勾选对当前页所有状态的行生效，翻页/换筛选/换项目即清空。
const selectedIds = ref(new Set<string>())
const deleteBusy = ref(false)
const deleteError = ref('')
const deleteNote = ref('')
const confirmOpen = ref(false)
const selectAllEl = ref<HTMLInputElement | null>(null)
let controller: AbortController | null = null
let requestSeq = 0

const pageNumber = computed(() => Math.floor(offset.value / limit.value) + 1)
const pageCount = computed(() => Math.max(1, Math.ceil(total.value / limit.value)))
const rangeText = computed(() => items.value.length
  ? `${offset.value + 1}–${offset.value + items.value.length}`
  : '0–0')
const projectTitle = computed(() => projectName.value || workspaceId.value || '未指定项目')

// 所有状态都可选可删（active／superseded／archived／removed 一视同仁，skip 只剩 not_found）。
const selectedPageIds = computed(() =>
  items.value.filter((item) => selectedIds.value.has(item.id)).map((item) => item.id))
const allPageSelected = computed(() =>
  items.value.length > 0 && selectedPageIds.value.length === items.value.length)
const deleteConfirmBody = computed(() =>
  `将把所选 ${selectedPageIds.value.length} 条记忆从 memory_items 表物理删除（不可恢复，含 superseded／archived／removed 历史行）。不可见或已不存在的行会被跳过。`)

watchEffect(() => {
  if (selectAllEl.value) {
    selectAllEl.value.indeterminate = selectedPageIds.value.length > 0 && !allPageSelected.value
  }
})

function clearSelection() {
  selectedIds.value = new Set()
}

function toggleSelect(id: string) {
  const next = new Set(selectedIds.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selectedIds.value = next
}

// 全选＝当前页（2026-12-03 用户拍定）：只作用于本页 active 行，删完翻页继续。
function toggleSelectAll() {
  const next = new Set<string>()
  if (!allPageSelected.value) for (const item of items.value) next.add(item.id)
  selectedIds.value = next
}

async function doDelete() {
  if (!selectedPageIds.value.length || deleteBusy.value) return
  deleteBusy.value = true
  deleteError.value = ''
  try {
    const result = await deleteDevMemoryItems({ workspaceId: workspaceId.value, ids: selectedPageIds.value })
    let note = `已删除 ${result.deleted.length} 条`
    if (result.skipped.length) {
      const detail = result.skipped.length <= 5
        ? '：' + result.skipped
            .map((s) => `${s.id}（不存在或不可见）`)
            .join('、')
        : ''
      note += `，跳过 ${result.skipped.length} 条${detail}`
    }
    deleteNote.value = note
    clearSelection()
    // 删完回第一页：留在原页码会因 total 变小而漂移错位。
    offset.value = 0
    await loadItems()
    confirmOpen.value = false
  } catch (cause) {
    deleteError.value = cause instanceof Error ? cause.message : '删除失败'
  } finally {
    deleteBusy.value = false
  }
}

function formatTime(value: string | null): string {
  if (!value) return '—'
  const time = new Date(value)
  return Number.isNaN(time.getTime()) ? value : time.toLocaleString()
}

function abortPending() {
  requestSeq++
  controller?.abort()
  controller = null
}

async function loadItems() {
  abortPending()
  clearSelection()
  items.value = []
  total.value = 0
  error.value = ''
  markdownUnavailable.value = false
  if (!workspaceId.value) {
    error.value = '缺少 workspaceId，请从项目右键菜单重新打开。'
    return
  }
  const seq = requestSeq
  controller = new AbortController()
  loading.value = true
  try {
    const result = await listDevMemoryItems({
      workspaceId: workspaceId.value,
      layer: layer.value,
      scope: scope.value,
      state: state.value,
      limit: limit.value,
      offset: offset.value,
      signal: controller.signal,
    })
    if (seq !== requestSeq) return
    items.value = result.items
    total.value = result.total
  } catch (cause) {
    if (seq !== requestSeq || (cause instanceof DOMException && cause.name === 'AbortError')) return
    markdownUnavailable.value = cause instanceof ApiError && cause.code === 118001
    error.value = markdownUnavailable.value
      ? '当前为 markdown 记忆模式，本页只观测 pipeline 的 memory_items。'
      : cause instanceof Error ? cause.message : '记忆读取失败'
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

function onFilter() {
  offset.value = 0
  deleteNote.value = ''
  void loadItems()
}

function changePage(next: number) {
  if (next < 0 || next >= pageCount.value || loading.value) return
  offset.value = next * limit.value
  void loadItems()
}

function openItem(item: MemoryDiagnosticItem) {
  selected.value = item
  detail.value?.showModal()
}

function closeDetail() {
  detail.value?.close()
}

async function loadProjectName() {
  projectName.value = ''
  if (!workspaceId.value) return
  try {
    const project = await getDialogueRetrievalProject(workspaceId.value)
    projectName.value = project.name
  } catch {
    projectName.value = ''
  }
}

onMounted(() => {
  void loadProjectName()
  void loadItems()
})

watch(() => props.workspaceId, () => {
  offset.value = 0
  deleteNote.value = ''
  deleteError.value = ''
  void loadProjectName()
  void loadItems()
})

onBeforeUnmount(() => abortPending())
</script>

<template>
  <main class="diagnostic-page memory-page">
    <header class="page-head">
      <div>
        <p class="eyebrow">DEV · 只读诊断</p>
        <h1>记忆诊断</h1>
        <p class="project-identity"><strong>{{ projectTitle }}</strong><code>{{ workspaceId || '—' }}</code></p>
      </div>
      <button type="button" class="status-toggle" :class="{ failed: !!error }" :aria-expanded="statusOpen"
        aria-controls="memory-status" @click="statusOpen = !statusOpen">
        <span class="status-dot" aria-hidden="true"></span>
        {{ error ? '读取异常' : loading ? '读取中' : 'pipeline' }}
        <span>{{ statusOpen ? '收起' : '展开' }}</span>
      </button>
    </header>

    <section v-if="statusOpen" id="memory-status" class="status-panel" aria-label="诊断状态详情">
      <p><strong>模式：</strong>pipeline；markdown 模式不提供此观测口。</p>
      <p><strong>可见范围：</strong>当前用户的跨项目 user 记忆，加当前项目的 workspace 记忆。</p>
      <p><strong>当前筛选：</strong>{{ layer }} / {{ scope }} / {{ state }}；每页 {{ limit }} 条。</p>
      <p><strong>最近读取：</strong>{{ error || (loading ? '请求中' : `成功，共 ${total} 条`) }}。</p>
    </section>

    <section class="query-panel" aria-label="记忆筛选">
      <label>层<select v-model="layer" :disabled="loading" @change="onFilter">
        <option value="all">全部层</option>
        <option value="resident">在场记录</option>
        <option value="recall">事后抽取</option>
      </select></label>
      <label>归属<select v-model="scope" :disabled="loading" @change="onFilter">
        <option value="all">全部可见</option>
        <option value="user">当前用户（跨项目）</option>
        <option value="workspace">当前项目</option>
      </select></label>
      <label>状态<select v-model="state" :disabled="loading" @change="onFilter">
        <option value="active">active（未过期）</option>
        <option value="superseded">superseded</option>
        <option value="removed">removed</option>
        <option value="archived">archived</option>
      </select></label>
      <label>条数<select v-model.number="limit" :disabled="loading" @change="onFilter">
        <option :value="10">10</option>
        <option :value="20">20</option>
        <option :value="50">50</option>
      </select></label>
      <button type="button" class="refresh-button" :disabled="loading" @click="loadItems">{{ loading ? '读取中…' : '刷新列表' }}</button>
    </section>

    <p class="scope-help">在场记录在每场 run 起手全量注入并在该场内冻结；事后抽取按需召回，也可由 search_memory 主动查询。user 记忆跨项目可见，其项目字段只记录来源。</p>

    <div class="result-head">
      <h2>记忆条目</h2>
      <div class="result-tools">
        <p class="result-count" aria-live="polite">共 {{ total }} 条，显示 {{ rangeText }} 条</p>
        <label v-if="items.length" class="select-all">
          <input ref="selectAllEl" type="checkbox" data-testid="memory-select-all" :checked="allPageSelected" @change="toggleSelectAll" />
          全选本页
        </label>
        <button
          type="button"
          class="delete-selected"
          data-testid="memory-delete-selected"
          :disabled="!selectedPageIds.length || loading || deleteBusy"
          @click="deleteError = ''; confirmOpen = true"
        >删除所选 ({{ selectedPageIds.length }})</button>
      </div>
    </div>

    <p v-if="deleteNote" class="delete-note" role="status" data-testid="memory-delete-note">{{ deleteNote }}</p>
    <p v-if="deleteError && !confirmOpen" class="error-banner" role="alert">{{ deleteError }}</p>
    <p v-if="error" class="error-banner" role="alert">{{ error }}</p>
    <p v-else-if="loading" class="empty-state" role="status">正在读取记忆…</p>
    <p v-else-if="!items.length" class="empty-state">当前筛选条件下没有记忆条目。</p>

    <div v-else class="memory-list">
      <div v-for="item in items" :key="item.id" class="memory-row" :class="{ checked: selectedIds.has(item.id) }">
        <!-- 勾选框对所有状态的行出现（2026-12-03 用户拍定「所有状态的都可以删除」；doc/102 §4.1）。 -->
        <label class="memory-check">
          <input
            type="checkbox"
            data-testid="memory-row-check"
            :checked="selectedIds.has(item.id)"
            :aria-label="`选中记忆 ${item.id}`"
            @change="toggleSelect(item.id)"
          />
        </label>
        <button type="button" class="memory-card" @click="openItem(item)">
          <div class="memory-card-head">
            <span class="badge">{{ item.layer }}</span>
            <span class="badge">{{ item.scope }}</span>
            <span class="badge" :class="item.state">{{ item.state }}</span>
            <code>{{ item.id }}</code>
            <time :datetime="item.createdAt">{{ formatTime(item.createdAt) }}</time>
          </div>
          <p class="memory-preview">{{ item.content }}</p>
          <div class="memory-source"><span>来源：{{ item.source }}</span><span>项目：{{ item.workspace || '—' }}</span><span>查看完整详情 →</span></div>
        </button>
      </div>
    </div>

    <nav v-if="!markdownUnavailable && total" class="pagination" aria-label="记忆分页">
      <button type="button" :disabled="loading || pageNumber <= 1" @click="changePage(pageNumber - 2)">上一页</button>
      <span>第 {{ pageNumber }} / {{ pageCount }} 页</span>
      <button type="button" :disabled="loading || pageNumber >= pageCount" @click="changePage(pageNumber)">下一页</button>
    </nav>

    <dialog ref="detail" class="detail-dialog" aria-labelledby="detail-title" @cancel.prevent="closeDetail"
      @click="(event) => { if (event.target === event.currentTarget) closeDetail() }">
      <article v-if="selected">
        <header class="detail-head"><div><p class="eyebrow">只读详情</p><h2 id="detail-title">记忆条目</h2></div>
          <button type="button" aria-label="关闭详情" @click="closeDetail">×</button></header>
        <div class="detail-body">
          <section><h3>正文</h3><pre class="memory-content">{{ selected.content }}</pre></section>
          <section><h3>引用原文</h3><pre class="memory-quote">{{ selected.quote || '—' }}</pre></section>
          <dl class="detail-fields">
            <div><dt>id</dt><dd><code>{{ selected.id }}</code></dd></div>
            <div><dt>层 / 归属 / 状态</dt><dd>{{ selected.layer }} / {{ selected.scope }} / {{ selected.state }}</dd></div>
            <div><dt>来源</dt><dd>{{ selected.source }}</dd></div>
            <div><dt>workspace</dt><dd><code>{{ selected.workspace || '—' }}</code></dd></div>
            <div><dt>sourceSessionId</dt><dd><code>{{ selected.sourceSessionId || '—' }}</code></dd></div>
            <div><dt>sourceRunId</dt><dd><code>{{ selected.sourceRunId || '—' }}</code></dd></div>
            <div><dt>sourceSeq</dt><dd>{{ selected.sourceSeq }}</dd></div>
            <div><dt>supersededBy</dt><dd><code>{{ selected.supersededBy || '—' }}</code></dd></div>
            <div><dt>conflictWith</dt><dd><code>{{ selected.conflictWith || '—' }}</code></dd></div>
            <div><dt>validFrom</dt><dd>{{ formatTime(selected.validFrom) }}</dd></div>
            <div><dt>expiresAt</dt><dd>{{ formatTime(selected.expiresAt) }}</dd></div>
            <div><dt>createdAt</dt><dd>{{ formatTime(selected.createdAt) }}</dd></div>
            <div><dt>updatedAt</dt><dd>{{ formatTime(selected.updatedAt) }}</dd></div>
            <div><dt>leftActiveAt</dt><dd>{{ formatTime(selected.leftActiveAt) }}</dd></div>
            <div><dt>removedAt</dt><dd>{{ formatTime(selected.removedAt) }}</dd></div>
          </dl>
        </div>
        <footer class="detail-foot"><button type="button" @click="closeDetail">关闭</button></footer>
      </article>
    </dialog>

    <ConfirmDialog
      v-if="confirmOpen"
      title="删除所选记忆"
      :body="deleteConfirmBody"
      confirm-text="删除"
      :busy="deleteBusy"
      :error="deleteError"
      @confirm="doDelete"
      @cancel="confirmOpen = false"
    />
  </main>
</template>

<style scoped>
.diagnostic-page {
  height: 100%;
  overflow: auto;
  padding: 2rem clamp(1rem, 4vw, 3rem) 3rem;
  color: var(--ink);
  background: var(--bg);
}
.page-head, .query-panel, .result-head, .pagination { max-width: 1100px; margin-inline: auto; }
.page-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 1rem; margin-bottom: 1.5rem; }
.eyebrow { margin: 0 0 .35rem; color: var(--muted); font-size: var(--text-xs); letter-spacing: .08em; }
h1 { margin: 0; font-size: 1.65rem; }
h2 { margin: 0; font-size: 1.05rem; }
h3 { margin: 0 0 .55rem; font-size: .9rem; }
p { line-height: 1.6; }
.project-identity { display: flex; flex-wrap: wrap; gap: .6rem; margin: .6rem 0 0; color: var(--muted); font-size: var(--text-sm); }
code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .85em; overflow-wrap: anywhere; }
.status-toggle { display: flex; align-items: center; gap: .5rem; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg-raised); color: var(--ink); padding: .6rem .8rem; cursor: pointer; white-space: nowrap; }
.status-toggle > span:last-child { color: var(--muted); font-size: var(--text-xs); }
.status-dot { width: .5rem; height: .5rem; border-radius: 50%; background: var(--accent); }
.status-toggle.failed { color: var(--danger); border-color: var(--danger); }
.status-toggle.failed .status-dot { background: var(--danger); }
.status-panel { max-width: 1100px; margin: -0.5rem auto 1rem; border: 1px solid var(--line); border-radius: 10px; background: var(--bg-raised); padding: .8rem 1rem; font-size: var(--text-sm); }
.status-panel p { margin: .25rem 0; }
.query-panel { display: flex; align-items: end; flex-wrap: wrap; gap: .8rem; padding: 1rem; border: 1px solid var(--line); border-radius: 12px; background: var(--bg-raised); }
label { display: grid; gap: .35rem; color: var(--muted); font-size: var(--text-xs); }
select, button { font: inherit; }
select { min-width: 8.5rem; border: 1px solid var(--line-strong); border-radius: 7px; background: var(--bg); color: var(--ink); padding: .5rem .6rem; }
.refresh-button { margin-left: auto; border: 1px solid var(--accent); border-radius: 7px; background: var(--accent); color: var(--accent-contrast, white); padding: .5rem .8rem; cursor: pointer; }
button:disabled { opacity: .5; cursor: not-allowed; }
.scope-help { max-width: 1100px; margin: .8rem auto 1.5rem; color: var(--muted); font-size: var(--text-xs); }
.result-head { display: flex; align-items: baseline; justify-content: space-between; gap: 1rem; margin-bottom: .8rem; }
.result-tools { display: flex; align-items: center; flex-wrap: wrap; gap: .8rem; }
.select-all { display: flex; align-items: center; gap: .35rem; color: var(--muted); font-size: var(--text-sm); cursor: pointer; }
.delete-selected { border: 1px solid var(--danger); border-radius: 7px; background: transparent; color: var(--danger); padding: .4rem .7rem; cursor: pointer; }
.delete-selected:hover:not(:disabled) { background: var(--danger-soft); }
.delete-note { max-width: 1100px; margin: 0 auto .8rem; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--bg-raised); color: var(--ink); padding: .6rem .9rem; font-size: var(--text-sm); overflow-wrap: anywhere; }
.result-count { margin: 0; color: var(--muted); font-size: var(--text-sm); }
.error-banner { max-width: 1100px; margin: 0 auto; border: 1px solid var(--danger); border-radius: 8px; background: var(--danger-soft); color: var(--danger); padding: .8rem 1rem; }
.empty-state { max-width: 1100px; margin: 0 auto; border: 1px dashed var(--line-strong); border-radius: 10px; color: var(--muted); text-align: center; padding: 3rem 1rem; }
.memory-list { max-width: 1100px; margin: auto; display: grid; gap: .7rem; }
.memory-row { display: flex; align-items: stretch; gap: .55rem; }
.memory-row .memory-card { flex: 1; min-width: 0; }
.memory-row.checked .memory-card { border-color: var(--accent); }
.memory-check { display: flex; align-items: center; padding-left: .15rem; cursor: pointer; }
.memory-check input { width: 1rem; height: 1rem; cursor: pointer; }
.memory-card { display: block; width: 100%; border: 1px solid var(--line); border-radius: 10px; background: var(--bg-raised); color: var(--ink); text-align: left; padding: .9rem 1rem; cursor: pointer; }
.memory-card:hover { border-color: var(--accent); }
.memory-card-head { display: flex; align-items: center; flex-wrap: wrap; gap: .45rem; color: var(--muted); font-size: var(--text-xs); }
.memory-card-head code { margin-right: auto; }
.badge { border: 1px solid var(--line-strong); border-radius: 999px; padding: .1rem .45rem; }
.badge.superseded, .badge.removed { color: var(--danger); }
.memory-preview { display: -webkit-box; overflow: hidden; -webkit-box-orient: vertical; -webkit-line-clamp: 2; margin: .7rem 0; white-space: pre-wrap; overflow-wrap: anywhere; font-size: var(--text-sm); }
.memory-source { display: flex; flex-wrap: wrap; gap: 1rem; color: var(--muted); font-size: var(--text-xs); }
.memory-source span:last-child { margin-left: auto; color: var(--accent-ink); }
.pagination { display: flex; justify-content: center; align-items: center; gap: 1rem; margin-top: 1.5rem; color: var(--muted); font-size: var(--text-sm); }
.pagination button { border: 1px solid var(--line-strong); border-radius: 7px; background: var(--bg-raised); color: var(--ink); padding: .45rem .7rem; cursor: pointer; }
.detail-dialog { width: min(760px, calc(100vw - 2rem)); max-height: 85vh; overflow: auto; border: 1px solid var(--line-strong); border-radius: 14px; background: var(--bg-raised); color: var(--ink); padding: 0; box-shadow: var(--shadow); }
.detail-dialog::backdrop { background: rgb(0 0 0 / 45%); }
.detail-head, .detail-foot { display: flex; align-items: center; justify-content: space-between; gap: 1rem; padding: 1rem 1.2rem; }
.detail-head { border-bottom: 1px solid var(--line); }
.detail-head button, .detail-foot button { border: 1px solid var(--line-strong); border-radius: 7px; background: var(--bg); color: var(--ink); cursor: pointer; padding: .4rem .7rem; }
.detail-head button { font-size: 1.3rem; line-height: 1; }
.detail-body { display: grid; gap: 1.2rem; padding: 1.2rem; }
.memory-content, .memory-quote { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; font: inherit; line-height: 1.65; }
.memory-quote { border-left: 3px solid var(--line-strong); padding-left: .8rem; color: var(--muted); }
.detail-fields { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .6rem 1.2rem; margin: 0; }
.detail-fields div { border-top: 1px solid var(--line); padding-top: .5rem; }
dt { color: var(--muted); font-size: var(--text-xs); }
dd { margin: .2rem 0 0; overflow-wrap: anywhere; font-size: var(--text-sm); }
.detail-foot { justify-content: flex-end; border-top: 1px solid var(--line); }
@media (max-width: 640px) {
  .page-head { display: grid; }
  .refresh-button { margin-left: 0; }
  .memory-card-head code { width: 100%; margin-right: 0; }
  .detail-fields { grid-template-columns: 1fr; }
}
</style>
