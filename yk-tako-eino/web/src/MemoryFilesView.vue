<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { getDevMemoryFile, type DevMemoryFile } from './api'

const props = defineProps<{ workspaceId: string }>()
const target = ref<'user' | 'workspace'>('user')
const file = ref<DevMemoryFile | null>(null)
const loading = ref(false)
const error = ref('')
let controller: AbortController | null = null
let requestSeq = 0

async function load() {
  requestSeq++
  controller?.abort()
  const seq = requestSeq
  file.value = null
  error.value = ''
  if (target.value === 'workspace' && !props.workspaceId.trim()) {
    error.value = '缺少 workspaceId，请从项目右键菜单重新打开。'
    return
  }
  controller = new AbortController()
  loading.value = true
  try {
    const result = await getDevMemoryFile({
      target: target.value,
      workspaceId: target.value === 'workspace' ? props.workspaceId.trim() : undefined,
      signal: controller.signal,
    })
    if (seq !== requestSeq) return
    file.value = result
  } catch (cause) {
    if (seq !== requestSeq || (cause instanceof DOMException && cause.name === 'AbortError')) return
    error.value = cause instanceof Error ? cause.message : '记忆文件读取失败'
  } finally {
    if (seq === requestSeq) loading.value = false
  }
}

onMounted(() => void load())
watch(target, () => void load())
watch(() => props.workspaceId, () => void load())
onBeforeUnmount(() => {
  requestSeq++
  controller?.abort()
})
</script>

<template>
  <main class="diagnostic-page files-page">
    <header class="page-head">
      <div>
        <p class="eyebrow">DEV · 只读诊断</p>
        <h1>记忆文件</h1>
        <p class="project-identity"><code>{{ workspaceId || '—' }}</code></p>
      </div>
      <button type="button" class="refresh-button" :disabled="loading" @click="load">
        {{ loading ? '读取中…' : '刷新' }}
      </button>
    </header>

    <p class="scope-help">
      这里读 markdown 模式的记忆文件原文（USER.md / 项目 MEMORY.md）。
      pipeline 模式的记忆在数据库里，看「Memory items」页签；文件不存在或为空是空记忆的正常起点。
    </p>

    <section class="query-panel" aria-label="记忆文件目标">
      <div class="target-switch" role="tablist" aria-label="文件目标">
        <button type="button" role="tab" :aria-selected="target === 'user'" :disabled="loading" @click="target = 'user'">USER.md</button>
        <button type="button" role="tab" :aria-selected="target === 'workspace'" :disabled="loading" @click="target = 'workspace'">项目 MEMORY.md</button>
      </div>
      <p v-if="file" class="usage">
        <strong>{{ file.fileName }}</strong>
        <template v-if="file.usageKnown">· {{ file.usedRunes }} / {{ file.cap }} 字符 · {{ file.entryCount }} 条</template>
        <template v-else>· 用量未知（格式读不懂，不报 0 冒充空文件）</template>
      </p>
    </section>

    <p v-if="error" class="error-banner" role="alert">{{ error }}</p>
    <p v-if="file?.parseError" class="error-banner" role="alert">解析失败：{{ file.parseError }}</p>

    <pre v-if="file && file.content" class="file-content">{{ file.content }}</pre>
    <p v-else-if="file && !loading" class="empty-state">文件不存在或为空。</p>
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
.page-head, .query-panel, .scope-help, .error-banner, .file-content, .empty-state { max-width: 1100px; margin-inline: auto; }
.page-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 1rem; margin-bottom: 1rem; }
.eyebrow { margin: 0 0 .35rem; color: var(--muted); font-size: var(--text-xs); letter-spacing: .08em; }
h1 { margin: 0; font-size: 1.65rem; }
.project-identity { display: flex; flex-wrap: wrap; gap: .6rem; margin: .6rem 0 0; color: var(--muted); font-size: var(--text-sm); }
code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .85em; overflow-wrap: anywhere; }
.scope-help { margin-block: .8rem 1.2rem; color: var(--muted); font-size: var(--text-xs); line-height: 1.6; }
.query-panel { display: flex; align-items: center; flex-wrap: wrap; gap: .8rem; padding: 1rem; border: 1px solid var(--line); border-radius: 12px; background: var(--bg-raised); margin-bottom: 1rem; }
.target-switch { display: flex; gap: .5rem; }
.target-switch button { font: inherit; border: 1px solid var(--line-strong); border-radius: 7px; background: var(--bg); color: var(--ink); padding: .5rem .8rem; cursor: pointer; }
.target-switch button[aria-selected="true"] { border-color: var(--accent); color: var(--accent-ink); background: var(--accent-soft, var(--bg-raised)); }
button:disabled { opacity: .5; cursor: not-allowed; }
.usage { margin: 0; color: var(--muted); font-size: var(--text-sm); }
.refresh-button { margin-left: auto; border: 1px solid var(--accent); border-radius: 7px; background: var(--accent); color: var(--accent-contrast, white); padding: .5rem .8rem; cursor: pointer; font: inherit; }
.error-banner { border: 1px solid var(--danger); border-radius: 8px; background: var(--danger-soft); color: var(--danger); padding: .8rem 1rem; margin-bottom: 1rem; }
.file-content { border: 1px solid var(--line); border-radius: 10px; background: var(--bg-raised); padding: 1rem 1.2rem; white-space: pre-wrap; overflow-wrap: anywhere; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: var(--text-sm); line-height: 1.65; }
.empty-state { border: 1px dashed var(--line-strong); border-radius: 10px; color: var(--muted); text-align: center; padding: 3rem 1rem; }
@media (max-width: 640px) {
  .page-head { display: grid; }
  .refresh-button { margin-left: 0; }
}
</style>