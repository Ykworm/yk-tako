<script setup lang="ts">
import { ref, watch } from 'vue'
import DialogueRetrievalView from './DialogueRetrievalView.vue'
import MemoryDiagnosticsView from './MemoryDiagnosticsView.vue'
import MemoryFilesView from './MemoryFilesView.vue'

const props = defineProps<{ workspaceId: string }>()

type Tab = 'dialogue' | 'memory' | 'files'
function readTab(): Tab {
  const value = new URLSearchParams(location.search).get('tab')
  return value === 'memory' || value === 'files' ? value : 'dialogue'
}
const tab = ref<Tab>(readTab())
watch(tab, (value) => {
  const params = new URLSearchParams(location.search)
  params.set('tab', value)
  history.replaceState(null, '', `${location.pathname}?${params}`)
})
</script>

<template>
  <div class="diagnostics-shell">
    <nav class="diag-tabs" role="tablist" aria-label="诊断视图">
      <button type="button" role="tab" :aria-selected="tab === 'dialogue'" @click="tab = 'dialogue'">对话原文</button>
      <button type="button" role="tab" :aria-selected="tab === 'memory'" @click="tab = 'memory'">Memory items</button>
      <button type="button" role="tab" :aria-selected="tab === 'files'" @click="tab = 'files'">记忆文件</button>
    </nav>
    <!-- KeepAlive：tab 切走不丢筛选与查询结果；首次点到才挂载、才发请求。 -->
    <KeepAlive>
      <DialogueRetrievalView v-if="tab === 'dialogue'" :workspace-id="props.workspaceId" />
    </KeepAlive>
    <KeepAlive>
      <MemoryDiagnosticsView v-if="tab === 'memory'" :workspace-id="props.workspaceId" />
    </KeepAlive>
    <KeepAlive>
      <MemoryFilesView v-if="tab === 'files'" :workspace-id="props.workspaceId" />
    </KeepAlive>
  </div>
</template>

<style scoped>
.diagnostics-shell { flex: 1; min-width: 0; display: flex; flex-direction: column; height: 100%; }
.diag-tabs { display: flex; gap: .4rem; padding: .6rem clamp(1rem, 4vw, 3rem) 0; border-bottom: 1px solid var(--line); background: var(--bg); }
.diag-tabs button { font: inherit; border: 1px solid transparent; border-bottom: none; border-radius: 8px 8px 0 0; background: transparent; color: var(--muted); padding: .55rem .95rem; cursor: pointer; }
.diag-tabs button:hover { color: var(--ink); }
.diag-tabs button[aria-selected="true"] { border-color: var(--line); background: var(--bg-raised); color: var(--ink); }
.diagnostics-shell > :deep(.diagnostic-page) { flex: 1; min-height: 0; }
</style>