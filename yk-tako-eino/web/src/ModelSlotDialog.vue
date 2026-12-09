<script setup lang="ts">
// 管理员「代配模型」对话框（doc/109 第一包 M4 / 契约 §6、§9）。
//
// 弹窗外壳照 CreateProjectDialog.vue 那一套（遮罩 + 居中 + raised 底 + 右上角 ×），
// 里面是三张 ModelSlotCard。这个组件只管**摆出来**——网络请求由调用方做：
// 保存走 PUT /api/tenants/:id/members/:user_id/model-slots/:slot，删除走同一个路径的 DELETE。
import { onBeforeUnmount, onMounted } from 'vue'
import ModelSlotCard from './ModelSlotCard.vue'
import type { CatalogProvider, ModelSlotName, ModelSlotView, ModelSlotWrite } from './configureApi'
import { SLOT_META, SLOT_ORDER } from './modelSlot'

const props = withDefaults(
  defineProps<{
    /** 标题（一般是「代配模型：xxx」）。 */
    title: string
    /** 被代配那位此刻存着的三格。 */
    views: Record<ModelSlotName, ModelSlotView | null>
    busy?: boolean
    error?: string
    /** 供应商目录（doc/111 级联）。null = 还没拉到——退回手填引用。 */
    catalog?: CatalogProvider[] | null
  }>(),
  { busy: false, error: '', catalog: null },
)

const emit = defineEmits<{
  save: [slot: ModelSlotName, payload: ModelSlotWrite]
  remove: [slot: ModelSlotName]
  cancel: []
}>()

function onKeydown(ev: KeyboardEvent) {
  if (ev.key !== 'Escape') return
  ev.preventDefault()
  if (!props.busy) emit('cancel')
}

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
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
      <div class="dialog" role="dialog" aria-modal="true" :aria-label="title">
        <div class="head">
          <h2>{{ title }}</h2>
          <button type="button" class="close" aria-label="关闭" :disabled="busy" @click="emit('cancel')">×</button>
        </div>
        <p class="lead">
          写进这位成员自己的三格。改地址不用重填密钥——密钥框留空就是不改那把钥匙。
        </p>
        <p v-if="error" class="error" role="alert">{{ error }}</p>
        <div class="slots">
          <ModelSlotCard
            v-for="slotName in SLOT_ORDER"
            :key="slotName"
            :slot-name="slotName"
            :title="SLOT_META[slotName].title"
            :view="views[slotName]"
            :placeholder="SLOT_META[slotName].placeholder"
            :busy="busy"
            :catalog="catalog"
            @save="emit('save', slotName, $event)"
            @remove="emit('remove', slotName)"
          />
        </div>
        <div class="actions">
          <button type="button" class="cancel" :disabled="busy" @click="emit('cancel')">关闭</button>
        </div>
      </div>
    </div>
  </Teleport>
</template>

<style scoped>
/* 浮层纪律与 ConfirmDialog / CreateProjectDialog 同一套：遮罩 + 居中 + raised 底。 */
.overlay {
  position: fixed;
  inset: 0;
  z-index: 60;
  display: grid;
  place-items: center;
  padding: var(--space-5);
  background: rgba(16, 17, 20, 0.45);
  overflow: auto;
}

.dialog {
  width: min(100%, 46rem);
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
  margin-bottom: var(--space-3);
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

.lead {
  margin: 0 0 var(--space-3);
  color: var(--ink-soft);
  font-size: var(--text-sm);
  line-height: 1.6;
}

.error {
  margin: 0 0 var(--space-3);
  color: var(--danger);
  background: var(--danger-soft);
  border-radius: var(--radius-control);
  padding: var(--space-2) var(--space-3);
  font-size: var(--text-sm);
  line-height: 1.5;
}

.slots {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.actions {
  display: flex;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-top: var(--space-4);
}

button {
  height: 32px;
  border-radius: var(--radius-control);
  padding: 0 var(--space-4);
  font-size: var(--text-sm);
  font-weight: 500;
  border: 1px solid var(--line-strong);
  background: var(--bg-raised);
}

.cancel { color: var(--ink-soft); }
.cancel:hover:not(:disabled) { background: var(--hover); }
button:disabled { opacity: 0.55; }
</style>
