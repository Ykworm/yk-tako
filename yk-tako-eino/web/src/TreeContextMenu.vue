<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'

// 侧栏右键菜单（doc/50）：项目行与对话行共用一个弹层，Teleport 到 body、钉在光标处。
//
// 两态：菜单（「更换图标」「删除」两项）↔ emoji 网格（点「更换图标」后原地切换，含
// 「无图标」复位）。图标集合与服务端 internal/runengine/icons.go 的 sessionIcons 是
// 同一份白名单的镜像（顺序也对齐）——非法值服务端回 400 111002，两边集合不同步时
// 活体验收一次就红。改集合 = 改契约，两边同批动。
//
// 关闭：外点（pointerdown 捕获段）/ Escape / 任何容器的滚动——菜单钉在光标坐标上，
// 容器一滚位置就错了，与其跟着挪不如关掉，下一场右键重开。
const props = defineProps<{
  x: number
  y: number
  // 这一行当前的图标；空串 = 没设（网格里没有高亮项）。
  currentIcon: string
  // 默认项目不可删（服务端 114005 必拒）：不渲染「删除」项，不给必败按钮。
  canDelete: boolean
  canDiagnose?: boolean
  busy?: boolean
  error?: string
}>()

const emit = defineEmits<{
  'change-icon': [icon: string]
  diagnose: []
  remove: []
  close: []
}>()

// 与服务端 internal/runengine/icons.go 的 sessionIcons 同一份集合。
const ICONS = [
  '📌', '🎯', '📚', '🧪', '🛠️', '💡', '🚀', '🌱',
  '🔥', '⭐', '🧩', '📝', '🗂️', '🐛', '✅', '🎨',
  '🔍', '🤖', '💬', '📈', '🧠', '⚡', '🌊', '🏠',
]

const mode = ref<'menu' | 'picker'>('menu')
const rootEl = ref<HTMLElement | null>(null)

function onDocPointer(e: PointerEvent) {
  if (rootEl.value && e.target instanceof Node && !rootEl.value.contains(e.target)) emit('close')
}
function onKey(e: KeyboardEvent) {
  if (e.key === 'Escape') emit('close')
}
function onScroll() {
  emit('close')
}
onMounted(() => {
  window.addEventListener('pointerdown', onDocPointer, true)
  window.addEventListener('keydown', onKey)
  // capture：滚动发生在树容器/页面任何一层都算，不要求 target 是 window。
  window.addEventListener('scroll', onScroll, true)
})
onUnmounted(() => {
  window.removeEventListener('pointerdown', onDocPointer, true)
  window.removeEventListener('keydown', onKey)
  window.removeEventListener('scroll', onScroll, true)
})

// 贴边：菜单/网格的估计宽高，超视口就往回收，别在屏幕边缘裁掉一半。
const style = computed(() => {
  const w = mode.value === 'picker' ? 248 : 190
  const h = mode.value === 'picker' ? 260 : 46 + (props.canDiagnose ? 1 : 0) * 40 + (props.canDelete ? 1 : 0) * 40 + (props.error ? 28 : 0)
  const left = Math.max(8, Math.min(props.x, window.innerWidth - w - 8))
  const top = Math.max(8, Math.min(props.y, window.innerHeight - h - 8))
  return { left: `${left}px`, top: `${top}px` }
})
</script>

<template>
  <Teleport to="body">
    <div ref="rootEl" class="tree-menu" :style="style" role="menu" @contextmenu.prevent>
      <template v-if="mode === 'menu'">
        <button
          v-if="canDiagnose"
          type="button"
          class="tree-menu-item"
          role="menuitem"
          :disabled="busy"
          @click="emit('diagnose')"
        >
          <span class="tree-menu-emoji" aria-hidden="true">🔎</span>
          <span>项目诊断</span>
        </button>
        <button type="button" class="tree-menu-item" role="menuitem" :disabled="busy" @click="mode = 'picker'">
          <span class="tree-menu-emoji" aria-hidden="true">{{ currentIcon || '🙂' }}</span>
          <span>更换图标</span>
        </button>
        <button
          v-if="canDelete"
          type="button"
          class="tree-menu-item danger"
          role="menuitem"
          :disabled="busy"
          @click="emit('remove')"
        >
          <span class="tree-menu-emoji" aria-hidden="true">🗑️</span>
          <span>删除</span>
        </button>
      </template>
      <template v-else>
        <div class="tree-menu-head">
          <button type="button" class="tree-menu-back" :disabled="busy" @click="mode = 'menu'">‹ 返回</button>
        </div>
        <div class="tree-menu-grid">
          <button
            v-for="ic in ICONS"
            :key="ic"
            type="button"
            class="tree-menu-cell"
            :class="{ on: ic === currentIcon }"
            :disabled="busy"
            @click="emit('change-icon', ic)"
          >{{ ic }}</button>
        </div>
        <button type="button" class="tree-menu-item" :disabled="busy" @click="emit('change-icon', '')">
          <span class="tree-menu-emoji" aria-hidden="true">∅</span>
          <span>无图标</span>
        </button>
      </template>
      <p v-if="error" class="tree-menu-error" role="alert">{{ error }}</p>
    </div>
  </Teleport>
</template>

<style scoped>
.tree-menu {
  position: fixed;
  z-index: 70;
  min-width: 10.75rem;
  background: var(--bg-raised);
  border: 1px solid var(--line-strong);
  border-radius: 10px;
  box-shadow: var(--shadow);
  padding: 0.3rem;
  display: flex;
  flex-direction: column;
  gap: 0.15rem;
}
.tree-menu-item {
  display: flex;
  align-items: center;
  gap: 0.45rem;
  border: 0;
  background: transparent;
  border-radius: 8px;
  padding: 0.4rem 0.5rem;
  font-size: var(--text-sm);
  color: var(--ink);
  text-align: left;
}
.tree-menu-item:hover:not(:disabled) {
  background: var(--hover);
}
.tree-menu-item.danger {
  color: var(--danger);
}
.tree-menu-item.danger:hover:not(:disabled) {
  background: var(--danger-soft);
}
.tree-menu-emoji {
  flex: none;
  width: 1.1rem;
  text-align: center;
}
.tree-menu-head {
  display: flex;
  justify-content: flex-start;
}
.tree-menu-back {
  border: 0;
  background: transparent;
  padding: 0.15rem 0.35rem;
  font-size: var(--text-xs);
  color: var(--muted);
}
.tree-menu-back:hover:not(:disabled) {
  color: var(--accent-ink);
}
.tree-menu-grid {
  display: grid;
  grid-template-columns: repeat(8, 1.65rem);
  gap: 0.1rem;
  padding: 0.15rem 0.1rem 0.35rem;
}
.tree-menu-cell {
  border: 0;
  background: transparent;
  border-radius: 6px;
  font-size: 1rem;
  line-height: 1.6;
  padding: 0;
}
.tree-menu-cell:hover:not(:disabled) {
  background: var(--hover);
}
.tree-menu-cell.on {
  background: var(--accent-soft);
  box-shadow: 0 0 0 1px var(--accent) inset;
}
.tree-menu-error {
  margin: 0.15rem 0.2rem 0.1rem;
  font-size: var(--text-xs);
  line-height: 1.45;
  color: var(--danger);
}
button:disabled {
  opacity: 0.55;
}
</style>
