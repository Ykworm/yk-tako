<script setup lang="ts">
// 管理员「代配模型」对话框（doc/109 第一包 M4 / 契约 §6、§9）。
//
// 弹窗外壳照 CreateProjectDialog.vue 那一套（遮罩 + 居中 + raised 底 + 右上角 ×），
// 里面是三张 ModelSlotCard。这个组件只管**摆出来**——网络请求由调用方做：
// 保存走 PUT /api/tenants/:id/members/:user_id/model-slots/:slot，删除走同一个路径的 DELETE。
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import ModelSlotCard from './ModelSlotCard.vue'
import type { CatalogProvider, ModelSlotName, ModelSlotView, ModelSlotWrite } from './configureApi'
import { SLOT_META, SLOT_ORDER, modelsForSlot, providerById } from './modelSlot'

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
    /** 网关已配置且启用（doc/112）：显示「经网关代配」模式。 */
    gatewayEnabled?: boolean
  }>(),
  { busy: false, error: '', catalog: null, gatewayEnabled: false },
)

const emit = defineEmits<{
  save: [slot: ModelSlotName, payload: ModelSlotWrite]
  remove: [slot: ModelSlotName]
  cancel: []
  gatewaySave: [payload: { slot: ModelSlotName; ref: string; reasoningLevel?: string; budget?: { maxLimit: number; resetDuration: string } }]
}>()

// ===== 经网关代配（doc/112 M6）：选格 → 选模型（目录级联）→ 填额度 → 提交 =====
const mode = ref<'manual' | 'gateway'>('manual')
const gw = reactive({
  slot: 'agent' as ModelSlotName,
  providerId: '',
  modelId: '',
  reasoningLevel: '',
  maxLimit: '',
  resetDuration: '1d',
})
const gwProvider = computed(() => providerById(props.catalog, gw.providerId))
const gwModels = computed(() => modelsForSlot(gwProvider.value, gw.slot))
const gwLevels = computed(() => gwModels.value.find((m) => m.id === gw.modelId)?.reasoningValues ?? [])

function onGwProviderChange() {
  const list = modelsForSlot(gwProvider.value, gw.slot)
  if (!list.some((m) => m.id === gw.modelId)) gw.modelId = list[0]?.id ?? ''
  if (!gwLevels.value.includes(gw.reasoningLevel)) gw.reasoningLevel = ''
}
function onGwModelChange() {
  if (!gwLevels.value.includes(gw.reasoningLevel)) gw.reasoningLevel = ''
}
function onGwSlotChange() {
  // 换格要重滤模型（embedding 格只列 embedding 模型）。
  const list = modelsForSlot(gwProvider.value, gw.slot)
  if (!list.some((m) => m.id === gw.modelId)) gw.modelId = list[0]?.id ?? ''
  if (!gwLevels.value.includes(gw.reasoningLevel)) gw.reasoningLevel = ''
}
function submitGateway() {
  if (!gw.providerId || !gw.modelId) return
  const maxLimit = Number(gw.maxLimit)
  const payload: { slot: ModelSlotName; ref: string; reasoningLevel?: string; budget?: { maxLimit: number; resetDuration: string } } = {
    slot: gw.slot,
    ref: `${gw.providerId}/${gw.modelId}`,
  }
  if (gw.reasoningLevel) payload.reasoningLevel = gw.reasoningLevel
  if (gw.maxLimit.trim() && maxLimit > 0) payload.budget = { maxLimit, resetDuration: gw.resetDuration }
  emit('gatewaySave', payload)
}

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
        <div v-if="gatewayEnabled" class="tabs mode-tabs" role="tablist">
          <button type="button" role="tab" :class="{ on: mode === 'manual' }" @click="mode = 'manual'">手工代配</button>
          <button type="button" role="tab" :class="{ on: mode === 'gateway' }" @click="mode = 'gateway'">经网关代配</button>
        </div>
        <p v-if="error" class="error" role="alert">{{ error }}</p>

        <div v-if="gatewayEnabled && mode === 'gateway'" class="gw-form">
          <p class="lead">
            后端调网关开一把虚拟 key（可限额度）写进这一格——成员什么都不用填。
            真实 key 只在网关侧（Bifrost UI 登记）。
          </p>
          <div class="fields">
            <label>格
              <select v-model="gw.slot" @change="onGwSlotChange">
                <option v-for="s in SLOT_ORDER" :key="s" :value="s">{{ SLOT_META[s].title }}</option>
              </select>
            </label>
            <label>供应商
              <select v-model="gw.providerId" @change="onGwProviderChange">
                <option value="" disabled>选供应商</option>
                <option v-for="p in catalog" :key="p.id" :value="p.id">{{ p.name }}</option>
              </select>
            </label>
            <label>模型
              <select v-model="gw.modelId" @change="onGwModelChange">
                <option v-for="m in gwModels" :key="m.id" :value="m.id">{{ m.name }}</option>
              </select>
            </label>
            <label v-if="gwLevels.length">思考档位
              <select v-model="gw.reasoningLevel">
                <option value="">默认（不调）</option>
                <option v-for="lv in gwLevels" :key="lv" :value="lv">{{ lv }}</option>
              </select>
            </label>
            <label>额度上限（美元，留空不限）
              <input v-model="gw.maxLimit" placeholder="5" />
            </label>
            <label>重置周期
              <select v-model="gw.resetDuration">
                <option value="30s">30s</option><option value="5m">5m</option><option value="1h">1h</option>
                <option value="1d">1d</option><option value="1w">1w</option><option value="1M">1M</option><option value="1Q">1Q</option>
              </select>
            </label>
          </div>
          <p v-if="gw.slot === 'embedding'" class="gw-warn">
            embedding 格走网关会换索引空间号（地址变了）——保存后后台会给这位成员可见的记忆补算向量（doc/109 §9.3「换 embedding＝重算」）。
          </p>
          <div class="row">
            <button type="button" class="primary" :disabled="busy || !gw.providerId || !gw.modelId" @click="submitGateway">
              {{ busy ? '正在代配…' : '开虚拟 key 并写入这一格' }}
            </button>
          </div>
        </div>

        <div v-show="mode === 'manual'" class="slots">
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

.mode-tabs { display: flex; gap: 0.4rem; margin-bottom: var(--space-3); }
.mode-tabs button { height: 30px; padding: 0 var(--space-3); border: 1px solid var(--line-strong); background: var(--bg-raised); border-radius: var(--radius-control); font-size: var(--text-sm); }
.mode-tabs button.on { border-color: var(--accent); color: var(--accent-ink); background: var(--accent-soft); }
.gw-form .fields { display: grid; grid-template-columns: 1fr 1fr; gap: 0.7rem; margin-bottom: var(--space-3); }
.gw-form label { display: flex; flex-direction: column; gap: 0.3rem; font-size: 0.78rem; color: var(--ink-soft); }
.gw-form input, .gw-form select { width: 100%; height: 36px; border: 1px solid var(--line-strong); border-radius: var(--radius-control); padding: 0 0.7rem; background: var(--bg-raised); font-size: var(--text-sm); }
.gw-form .gw-warn { color: var(--warn, #b45309); background: var(--danger-soft); border-radius: var(--radius-control); padding: var(--space-2) var(--space-3); font-size: var(--text-sm); }
.gw-form .primary { border: 0; background: var(--accent); color: #fff; height: 32px; border-radius: var(--radius-control); padding: 0 var(--space-4); font-size: var(--text-sm); }
.gw-form .row { display: flex; justify-content: flex-end; }
.cancel { color: var(--ink-soft); }
.cancel:hover:not(:disabled) { background: var(--hover); }
button:disabled { opacity: 0.55; }
</style>
