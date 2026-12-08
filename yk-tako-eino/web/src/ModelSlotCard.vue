<script setup lang="ts">
// 一格模型配置卡（doc/109 第一包 M4）。三处共用：
//   ① 「我的模型」标签页里的三格（用户级）
//   ② 团队设置页里的组织级两格（记忆抽取 / embedding）
//   ③ 管理员代配对话框里的三格
//
// 这张卡**只管显示与编辑，不碰网络**：保存与删除由调用方接（emit）。
// 三处的端点不一样（用户级 PUT/DELETE、代配 PUT/DELETE、组织级走 runtime-config 的整份 PUT），
// 塞进组件里就得开一堆 props 分支，不如让调用方决定。
//
// 密钥的一条硬规矩：**前端永远拿不到明文**（服务端只回指纹）。所以
//   - 编辑态的密钥框里**不填旧密钥**，留空 = 保留服务端那把（请求体里干脆不带 apiKey 键）；
//   - 要换钥匙就填新值；要清掉就勾「清掉这一格已有的密钥」（送空串）。
import { computed, reactive, ref, watch } from 'vue'
import type { ModelSlotEffective, ModelSlotName, ModelSlotView, ModelSlotWrite } from './configureApi'
import { SLOT_META, buildSlotWrite, effectiveLine, maskKeyFP, type SlotForm } from './modelSlot'

const props = withDefaults(
  defineProps<{
    /** 格名：'agent' | 'memory.extract' | 'embedding'。 */
    slotName: ModelSlotName
    /** 卡片标题；不给就用格名自带的那个。 */
    title?: string
    /** 服务端存着的那一格；null = 没配。 */
    view: ModelSlotView | null
    /** 此刻生效的那一份。给了才显示「当前生效：…」这一行（只有用户级三格有）。 */
    effective?: ModelSlotEffective | null
    /** 没配时显示的那句话；不给就用格名自带的那句。 */
    placeholder?: string
    busy?: boolean
  }>(),
  { title: '', effective: null, placeholder: '', busy: false },
)

const emit = defineEmits<{ save: [payload: ModelSlotWrite]; remove: [] }>()

const editing = ref(false)
const confirmingRemove = ref(false)
const showKey = ref(false)
const form = reactive<SlotForm>({ modelRef: '', baseUrl: '', protocol: '', apiKey: '', clearKey: false })

const heading = computed(() => props.title || SLOT_META[props.slotName].title)
const emptyText = computed(() => props.placeholder || SLOT_META[props.slotName].placeholder)
const hasKey = computed(() => !!props.view?.keyFP)

// seed 把表单重置成「服务端存着的那一格」。密钥框**永远是空的**——那里没有明文可填。
function seed(v: ModelSlotView | null) {
  form.modelRef = v?.ref || ''
  form.baseUrl = v?.baseUrl || ''
  form.protocol = v?.protocol || ''
  form.apiKey = ''
  form.clearKey = false
  showKey.value = false
}

function startEdit() {
  seed(props.view)
  editing.value = true
  confirmingRemove.value = false
}

function cancelEdit() {
  editing.value = false
  seed(props.view)
}

// 勾「清掉密钥」就把刚填的值抹掉：两个动作互斥，不能同时说「保留」和「清掉」。
function onClearKey() {
  if (form.clearKey) form.apiKey = ''
}

// 反过来：填了新值就取消「清掉」。
function onKeyInput() {
  if (form.apiKey) form.clearKey = false
}

function submit() {
  if (!form.modelRef.trim()) return
  emit('save', buildSlotWrite(form))
}

// 服务端那边改了（保存成功、或重新拉过），这张卡回到显示态，编辑框里的东西丢掉。
watch(
  () => props.view,
  (v) => {
    seed(v)
    editing.value = false
    confirmingRemove.value = false
  },
)
</script>

<template>
  <section class="slot">
    <div class="row spread">
      <h3>{{ heading }}</h3>
      <div class="row">
        <button v-if="!editing" type="button" :disabled="busy" @click="startEdit">编辑</button>
        <button v-if="editing" type="button" :disabled="busy" @click="cancelEdit">取消</button>
      </div>
    </div>

    <!-- 显示态 -->
    <template v-if="!editing">
      <p v-if="!view" class="muted">{{ emptyText }}</p>
      <ul v-else class="facts">
        <li><span class="k">模型</span><span class="v">{{ view.ref || '未填' }}</span></li>
        <li v-if="view.baseUrl"><span class="k">地址</span><span class="v">{{ view.baseUrl }}</span></li>
        <li v-if="view.protocol"><span class="k">协议</span><span class="v">{{ view.protocol }}</span></li>
        <li>
          <span class="k">密钥</span>
          <span class="v">{{ view.keyFP ? maskKeyFP(view.keyFP) : '这一格没有密钥' }}</span>
        </li>
      </ul>
      <p v-if="effective" class="effective">{{ effectiveLine(effective) }}</p>
      <div class="row">
        <template v-if="!confirmingRemove">
          <button v-if="view" type="button" class="danger" :disabled="busy" @click="confirmingRemove = true">
            删除这一格
          </button>
        </template>
        <template v-else>
          <span class="confirm">删掉这一格？</span>
          <button type="button" class="danger" :disabled="busy" @click="emit('remove')">确认删除</button>
          <button type="button" :disabled="busy" @click="confirmingRemove = false">取消</button>
        </template>
      </div>
    </template>

    <!-- 编辑态 -->
    <form v-else class="edit" @submit.prevent="submit">
      <div class="fields">
        <label>模型引用
          <input v-model="form.modelRef" placeholder="厂商/模型，如 deepseek/deepseek-chat" required />
        </label>
        <label>自定义地址
          <input v-model="form.baseUrl" placeholder="留空用厂商默认地址" />
        </label>
        <label>协议
          <select v-model="form.protocol">
            <option value="">默认</option>
            <option value="openai">openai</option>
            <option value="anthropic">anthropic</option>
          </select>
        </label>
        <label>密钥
          <span class="secret">
            <input
              v-model="form.apiKey"
              :type="showKey ? 'text' : 'password'"
              :placeholder="hasKey ? '已保存（留空则不改动）' : '填入密钥值（本地模型可以不填）'"
              :disabled="form.clearKey"
              autocomplete="off"
              @input="onKeyInput"
            />
            <button type="button" class="text" :disabled="form.clearKey" @click="showKey = !showKey">
              {{ showKey ? '隐藏' : '显示' }}
            </button>
          </span>
        </label>
      </div>
      <label v-if="hasKey" class="check">
        <input v-model="form.clearKey" type="checkbox" @change="onClearKey" />清掉这一格已有的密钥
      </label>
      <p class="muted">
        密钥只在保存时送一次，服务端只回指纹——明文不会再回到这个页面。留空就是不改那把钥匙。
      </p>
      <div class="row">
        <button type="submit" class="primary" :disabled="busy">{{ busy ? '正在保存…' : '保存' }}</button>
        <button type="button" :disabled="busy" @click="cancelEdit">取消</button>
      </div>
    </form>
  </section>
</template>

<style scoped>
.slot {
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-card);
  padding: 1.25rem;
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}
h3 { margin: 0; font-size: var(--text-lg); font-weight: 600; }
.row {
  display: flex;
  gap: 0.45rem;
  align-items: center;
  flex-wrap: wrap;
}
.row.spread { justify-content: space-between; }
.facts {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 0.35rem;
}
.facts li {
  display: flex;
  gap: 0.6rem;
  align-items: baseline;
  font-size: var(--text-sm);
}
.facts .k {
  color: var(--muted);
  min-width: 3.2rem;
  flex: none;
}
.facts .v {
  color: var(--ink);
  word-break: break-all;
}
.effective {
  margin: 0;
  color: var(--accent-ink);
  background: var(--accent-soft);
  border-radius: var(--radius-control);
  padding: 0.35rem 0.6rem;
  font-size: var(--text-sm);
}
.edit {
  display: flex;
  flex-direction: column;
  gap: 0.75rem;
}
.fields {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 0.7rem;
}
label {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
  font-size: 0.78rem;
  color: var(--ink-soft);
}
.check { flex-direction: row; align-items: center; font-size: var(--text-sm); }
.check input { width: auto; height: auto; }
.secret { position: relative; display: block; }
.secret input { padding-right: 2.9rem; }
input, select {
  width: 100%;
  height: 36px;
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-control);
  padding: 0 0.7rem;
  background: var(--bg-raised);
  font-size: var(--text-sm);
}
input:focus, select:focus {
  outline: none;
  border-color: var(--accent);
  box-shadow: 0 0 0 3px var(--accent-soft);
}
button {
  height: 32px;
  border: 1px solid var(--line-strong);
  background: var(--bg-raised);
  border-radius: var(--radius-control);
  padding: 0 0.8rem;
  font-size: var(--text-sm);
  font-weight: 500;
}
button:hover:not(:disabled) { background: var(--hover); }
.primary { border: 0; background: var(--accent); color: #fff; }
.primary:hover:not(:disabled) { background: var(--accent-ink); }
.primary:disabled, button:disabled { opacity: 0.55; }
.danger { border-color: var(--danger); background: var(--bg-raised); color: var(--danger); }
.danger:hover:not(:disabled) { background: var(--danger-soft); }
.text {
  border: 0;
  background: transparent;
  color: var(--muted);
  padding-inline: 0.4rem;
}
.confirm { color: var(--ink-soft); font-size: var(--text-sm); }
.muted { color: var(--muted); font-size: var(--text-sm); margin: 0; }
.secret .text {
  position: absolute;
  right: 0.45rem;
  top: 50%;
  height: 24px;
  transform: translateY(-50%);
  background: var(--bg);
  border-radius: var(--radius-control);
  padding: 0 0.45rem;
}
@media (max-width: 980px) {
  .fields { grid-template-columns: 1fr; }
}
</style>
