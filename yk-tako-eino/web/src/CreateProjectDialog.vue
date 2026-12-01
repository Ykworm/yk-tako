<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'

// 侧栏「新建项目」弹窗（图二形态）：标题行「创建项目 + ×」、项目名称输入、创建按钮。
// 接口与项目页同一个 POST /api/workspaces——调用方（App.vue）持有 busy/error，
// 组件只管输入与交互纪律：Enter 提交、Escape / 点遮罩 / × 关闭，打开即聚焦输入框。
const props = defineProps<{
  busy: boolean
  error: string
}>()

const emit = defineEmits<{ confirm: [name: string]; cancel: [] }>()

const name = ref('')
const inputEl = ref<HTMLInputElement | null>(null)

function submit() {
  if (props.busy || !name.value.trim()) return
  emit('confirm', name.value.trim())
}

function onKeydown(ev: KeyboardEvent) {
  if (ev.key !== 'Escape') return
  ev.preventDefault()
  if (!props.busy) emit('cancel')
}

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
  inputEl.value?.focus()
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
})

function onOverlay() {
  if (!props.busy) emit('cancel')
}
</script>

<template>
  <Teleport to="body">
    <div class="overlay" @click.self="onOverlay">
      <div class="dialog" role="dialog" aria-modal="true" aria-label="创建项目">
        <div class="head">
          <h2>创建项目</h2>
          <button type="button" class="close" aria-label="关闭" :disabled="busy" @click="emit('cancel')">×</button>
        </div>
        <form @submit.prevent="submit">
          <label class="field">
            项目名称
            <input
              ref="inputEl"
              v-model="name"
              type="text"
              maxlength="100"
              placeholder="新项目"
              autocomplete="off"
              :disabled="busy"
            />
          </label>
          <p v-if="error" class="error" role="alert">{{ error }}</p>
          <div class="actions">
            <button type="submit" class="primary" :disabled="busy || !name.trim()">
              {{ busy ? '正在创建…' : '创建' }}
            </button>
          </div>
        </form>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
/* 浮层纪律与 ConfirmDialog 同一套：遮罩 + 居中 + raised 底。 */
.overlay {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: var(--space-5);
  background: rgba(16, 17, 20, 0.45);
}

.dialog {
  width: min(100%, 27rem);
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-panel);
  padding: var(--space-5);
  box-shadow: var(--shadow);
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
  margin-bottom: var(--space-4);
}

h2 {
  margin: 0;
  font-size: var(--text-lg);
  font-weight: 600;
}

.close {
  width: 28px;
  height: 28px;
  border: 0;
  border-radius: var(--radius-control);
  background: transparent;
  color: var(--muted);
  font-size: 1.15rem;
  line-height: 1;
}
.close:hover:not(:disabled) {
  background: var(--hover);
  color: var(--ink);
}

.field {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
  font-size: 0.78rem;
  color: var(--ink-soft);
}

input {
  width: 100%;
  height: 36px;
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-control);
  padding: 0 0.7rem;
  background: var(--bg-raised);
  font-size: var(--text-sm);
}
input:focus {
  outline: none;
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
}

.error {
  margin: var(--space-3) 0 0;
  color: var(--danger);
  background: var(--danger-soft);
  border-radius: var(--radius-control);
  padding: var(--space-2) var(--space-3);
  font-size: var(--text-sm);
  line-height: 1.5;
}

.actions {
  display: flex;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-top: var(--space-4);
}

.primary {
  height: 32px;
  border-radius: var(--radius-control);
  padding: 0 var(--space-4);
  font-size: var(--text-sm);
  font-weight: 500;
  border: 1px solid var(--accent);
  background: var(--accent);
  color: #fff;
}
.primary:hover:not(:disabled) {
  border-color: var(--accent-ink);
  background: var(--accent-ink);
}

button:disabled,
input:disabled {
  opacity: 0.55;
}
</style>
