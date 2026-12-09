<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import {
  api,
  deleteMemberModelSlot,
  getGateway,
  getMemberModelSlot,
  postMemberGatewaySlot,
  putMemberModelSlot,
  type ModelSlotName,
  type ModelSlotView,
  type ModelSlotWrite,
} from './configureApi'
import { authFetch, clearAuth, rememberRole, switchTenant, tenantState } from './auth'
import ModelSlotDialog from './ModelSlotDialog.vue'
import { SLOT_ORDER, slotErrorText } from './modelSlot'
import { loadProviderCatalog, providerCatalog } from './providerCatalog'

type Member = { userId: string; email: string; role: string; status: string }
type Invite = { id: string; email: string; role: string; status: string; expiresAt: string }

const noticeKey = 'tako.members.notice'
const tenantId = tenantState.value.id

const phase = ref<'loading' | 'personal' | 'team' | 'error'>('loading')
const meId = ref('')
const myRole = ref(tenantState.value.role)
const members = ref<Member[]>([])
const invites = ref<Invite[]>([])
const banner = ref('')
const busy = ref(false)
const roleEpoch = ref(0)

const inviteEmail = ref('')
const inviteRole = ref('member')
const inviteLink = ref('')
const copied = ref(false)
const linkEl = ref<HTMLInputElement | null>(null)

const confirmRemove = ref('')
const transferOpen = ref(false)
const transferTarget = ref('')
const confirmLeave = ref(false)
const confirmArchive = ref(false)

const teamName = ref('')
const teamBusy = ref(false)
const teamError = ref('')

// 建一个团队工作区：个人工作区不搞成员制（服务端 tenant.kind=personal 没有成员表），
// 要和人一起用就建一个团队工作区。POST /api/tenants 建的就是团队租户（CreateTeamTenant）。
async function createTeamWorkspace() {
  if (teamBusy.value) return
  const name = teamName.value.trim()
  if (!name) {
    teamError.value = '给团队工作区起个名字'
    return
  }
  teamBusy.value = true
  teamError.value = ''
  try {
    const res = await api<{ tenant?: { id?: string } }>('POST', '/api/tenants', { name })
    if (res.body.code !== 0 || !res.body.data?.tenant?.id) {
      teamError.value = res.body.message || '创建失败'
      return
    }
    const switched = await switchTenant(res.body.data.tenant.id)
    if (!switched.ok) {
      teamError.value = switched.message
      return
    }
    teamName.value = ''
  } finally {
    teamBusy.value = false
  }
}

const isOwner = computed(() => myRole.value === 'owner')
// 代配模型是主人和管理员的权限（契约 §9）；普通成员和查看者看不到那个按钮。
const isAdmin = computed(() => myRole.value === 'owner' || myRole.value === 'admin')
const others = computed(() => members.value.filter((m) => m.userId !== meId.value))

function roleLabel(role: string): string {
  if (role === 'owner') return '所有者'
  if (role === 'admin') return '管理员'
  if (role === 'member') return '成员'
  if (role === 'viewer') return '查看者'
  return role
}

function statusLabel(status: string): string {
  if (status === 'pending') return '待处理'
  if (status === 'accepted') return '已接受'
  if (status === 'declined') return '已拒绝'
  if (status === 'revoked') return '已撤销'
  return status
}

function formatWhen(iso: string): string {
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return iso
  const p = (n: number) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`
}

function roleOptions(row: Member): { value: string; label: string }[] {
  const opts = [
    { value: 'admin', label: '管理员' },
    { value: 'member', label: '成员' },
    { value: 'viewer', label: '查看者' },
  ]
  if (row.role === 'owner') opts.unshift({ value: 'owner', label: '所有者' })
  return opts
}

function fail(message: string) {
  banner.value = message || '请求失败'
}

async function reloadTeam() {
  const [meRes, memberRes, inviteRes] = await Promise.all([
    api<{ userId: string; role: string }>('GET', '/api/auth/me'),
    api<{ members: Member[] }>('GET', `/api/tenants/${tenantId}/members`),
    api<{ invitations: Invite[] }>('GET', `/api/tenants/${tenantId}/invitations`),
  ])
  if (meRes.body.code !== 0 || !meRes.body.data) {
    fail(meRes.body.message)
    phase.value = 'error'
    return
  }
  if (memberRes.body.code !== 0 || !memberRes.body.data) {
    fail(memberRes.body.message)
    phase.value = 'error'
    return
  }
  if (inviteRes.body.code !== 0 || !inviteRes.body.data) {
    fail(inviteRes.body.message)
    phase.value = 'error'
    return
  }
  meId.value = meRes.body.data.userId
  members.value = memberRes.body.data.members
  invites.value = inviteRes.body.data.invitations
  const mine = members.value.find((m) => m.userId === meId.value)
  myRole.value = mine?.role || meRes.body.data.role
  rememberRole(myRole.value)
  if (!isOwner.value) {
    transferOpen.value = false
    confirmArchive.value = false
  }
  phase.value = 'team'
}

async function load() {
  const saved = sessionStorage.getItem(noticeKey)
  if (saved) {
    sessionStorage.removeItem(noticeKey)
    banner.value = saved
  }
  const res = await api<{ tenant: { kind: string } }>('GET', `/api/tenants/${tenantId}`)
  if (res.body.code !== 0 || !res.body.data?.tenant) {
    fail(res.body.message)
    phase.value = 'error'
    return
  }
  if (res.body.data.tenant.kind === 'personal') {
    phase.value = 'personal'
    return
  }
  await reloadTeam()
}

onMounted(() => {
  void load()
})

async function onRole(row: Member, ev: Event) {
  const next = (ev.target as HTMLSelectElement).value
  if (!next || next === row.role) return
  banner.value = ''
  busy.value = true
  try {
    const res = await api('PUT', `/api/tenants/${tenantId}/members/${row.userId}`, { role: next })
    if (res.body.code !== 0) {
      fail(res.body.message)
      roleEpoch.value++
      return
    }
    await reloadTeam()
  } finally {
    busy.value = false
  }
}

async function removeMember(row: Member) {
  banner.value = ''
  busy.value = true
  try {
    const res = await api('DELETE', `/api/tenants/${tenantId}/members/${row.userId}`)
    if (res.body.code !== 0) {
      fail(res.body.message)
      return
    }
    confirmRemove.value = ''
    await reloadTeam()
  } finally {
    busy.value = false
  }
}

async function sendInvite() {
  banner.value = ''
  copied.value = false
  inviteLink.value = ''
  busy.value = true
  try {
    const res = await api<{ inviteToken?: string }>('POST', `/api/tenants/${tenantId}/invitations`, {
      email: inviteEmail.value,
      role: inviteRole.value,
    })
    if (res.body.code !== 0 || !res.body.data?.inviteToken) {
      fail(res.body.message)
      return
    }
    inviteLink.value = `${location.origin}/invite/${res.body.data.inviteToken}`
    inviteEmail.value = ''
    await reloadTeam()
  } finally {
    busy.value = false
  }
}

async function copyLink() {
  if (!inviteLink.value) return
  try {
    await navigator.clipboard.writeText(inviteLink.value)
    copied.value = true
  } catch {
    linkEl.value?.focus()
    linkEl.value?.select()
    const ok = document.execCommand('copy')
    copied.value = ok
    if (!ok) fail('复制失败，请选中链接手动复制')
  }
}

async function revoke(row: Invite) {
  banner.value = ''
  busy.value = true
  try {
    const res = await api('DELETE', `/api/tenants/${tenantId}/invitations/${row.id}`)
    if (res.body.code !== 0) {
      fail(res.body.message)
      return
    }
    await reloadTeam()
  } finally {
    busy.value = false
  }
}

async function transfer() {
  if (!transferTarget.value) return
  banner.value = ''
  busy.value = true
  try {
    const res = await api('POST', `/api/tenants/${tenantId}/transfer-owner`, { userId: transferTarget.value })
    if (res.body.code !== 0) {
      fail(res.body.message)
      return
    }
    transferOpen.value = false
    transferTarget.value = ''
    await reloadTeam()
  } finally {
    busy.value = false
  }
}

// Cookie 化后没有第二张凭证可抄（前端不再持有任何 token，施工包 §9-3）：破坏性调用
// 必须趁会话还指着团队时打——PathTenantMatch 要求 URL 租户 = 会话的 active 租户。
// 成功后这个会话随成员资格一起失效（服务端规则：会话行 tenant 已不是有效成员 → 后续
// 一律 401），清登录态让用户重新登录；重新登录按 default 租户解析，正好落在个人工作区。
// 失败则会话还活着，原地展示错误即可。
async function depart(method: string, path: string) {
  banner.value = ''
  busy.value = true
  sessionStorage.removeItem(noticeKey)
  try {
    const res = await authFetch(path, { method })
    const body = (await res.json().catch(() => null)) as { code?: number; message?: string } | null
    if (res.ok && body?.code === 0) {
      sessionStorage.setItem(noticeKey, method === 'DELETE' ? '工作区已归档，请重新登录' : '已离开工作区，请重新登录')
      clearAuth()
      return
    }
    banner.value = body?.message || '请求失败'
  } catch {
    banner.value = '连不上引擎'
  } finally {
    busy.value = false
  }
}

function leave() {
  confirmLeave.value = false
  void depart('POST', `/api/tenants/${tenantId}/leave`)
}

function archive() {
  confirmArchive.value = false
  void depart('DELETE', `/api/tenants/${tenantId}`)
}

// ===== 代配模型（doc/109 第一包 M4；契约 §6）=====

// 级联目录（doc/111）：共享装载的 ref，模板里直接用（自动解包）。
const catalogRef = providerCatalog()

// 打开某位成员的「代配模型」对话框：先把他那三格读出来（没配的是 null）。
const proxyTarget = ref<Member | null>(null)
const proxyViews = ref<Record<ModelSlotName, ModelSlotView | null>>({
  agent: null,
  'memory.extract': null,
  embedding: null,
})
const proxyBusy = ref(false)
const proxyError = ref('')
// 网关是否已配置且启用（doc/112）：决定代配对话框显不显示「经网关代配」模式。
const proxyGatewayEnabled = ref(false)

async function openProxy(row: Member) {
  proxyTarget.value = row
  proxyError.value = ''
  proxyBusy.value = true
  // 级联要目录（doc/111）：共享装载，拉过就是无操作。
  void loadProviderCatalog(tenantId)
  // 网关模式（doc/112）：已配置且启用才显示「经网关代配」。
  void getGateway(tenantId).then((res) => {
    proxyGatewayEnabled.value = res.ok && !!res.data?.enabled
  })
  // 先清空：对话框是「打开就显示」的，不清的话上一位成员的那三格会闪一下。
  proxyViews.value = { agent: null, 'memory.extract': null, embedding: null }
  try {
    const results = await Promise.all(SLOT_ORDER.map((slot) => getMemberModelSlot(tenantId, row.userId, slot)))
    const views: Record<ModelSlotName, ModelSlotView | null> = {
      agent: null,
      'memory.extract': null,
      embedding: null,
    }
    for (let i = 0; i < SLOT_ORDER.length; i++) {
      const res = results[i]
      if (!res.ok) {
        proxyError.value = slotErrorText(res.code, res.message)
        return
      }
      views[SLOT_ORDER[i]] = res.data ?? null
    }
    proxyViews.value = views
  } finally {
    proxyBusy.value = false
  }
}

function closeProxy() {
  proxyTarget.value = null
  proxyError.value = ''
}

// 保存走代配端点（契约 §6）：写进这位成员**自己的**用户级表。
async function saveProxy(slot: ModelSlotName, payload: ModelSlotWrite) {
  const row = proxyTarget.value
  if (!row) return
  proxyBusy.value = true
  proxyError.value = ''
  try {
    const res = await putMemberModelSlot(tenantId, row.userId, slot, payload)
    if (!res.ok) {
      proxyError.value = slotErrorText(res.code, res.message)
      return
    }
    const next = { ...proxyViews.value }
    next[slot] = res.data ?? null
    proxyViews.value = next
  } finally {
    proxyBusy.value = false
  }
}

// 经网关代配（doc/112 M3）：后端开/复用 VK 写格，成功后重读三格。
async function saveProxyGateway(payload: { slot: ModelSlotName; ref: string; reasoningLevel?: string; budget?: { maxLimit: number; resetDuration: string } }) {
  const row = proxyTarget.value
  if (!row) return
  proxyBusy.value = true
  proxyError.value = ''
  try {
    const res = await postMemberGatewaySlot(tenantId, row.userId, payload)
    if (!res.ok) {
      proxyError.value = slotErrorText(res.code, res.message)
      return
    }
    const next = { ...proxyViews.value }
    next[payload.slot] = res.data ?? null
    proxyViews.value = next
  } finally {
    proxyBusy.value = false
  }
}

async function removeProxy(slot: ModelSlotName) {
  const row = proxyTarget.value
  if (!row) return
  proxyBusy.value = true
  proxyError.value = ''
  try {
    const res = await deleteMemberModelSlot(tenantId, row.userId, slot)
    if (!res.ok) {
      proxyError.value = slotErrorText(res.code, res.message)
      return
    }
    const next = { ...proxyViews.value }
    next[slot] = null
    proxyViews.value = next
  } finally {
    proxyBusy.value = false
  }
}
</script>

<template>
  <div class="stack">
    <p v-if="phase === 'loading'" class="muted">正在加载…</p>
    <!-- 个人工作区没有成员制（doc/48 C4）。原先写「个人工作区没有成员」——
         那句在 owner 视角下自相矛盾（你就是所有者），用户会当成 bug。
         改成说清楚「这是你一个人的」+ 给一条出路（建团队工作区）。 -->
    <section v-else-if="phase === 'personal'" class="card" data-personal-empty>
      <h3>这是你一个人的工作区</h3>
      <p class="muted">个人工作区不用邀请成员。要和人一起用，建一个团队工作区。</p>
      <div class="team-create">
        <input v-model="teamName" type="text" placeholder="团队工作区名称" autocomplete="off" />
        <button type="button" class="primary" :disabled="teamBusy" @click="createTeamWorkspace">
          {{ teamBusy ? '正在创建…' : '+ 创建团队工作区' }}
        </button>
      </div>
      <p v-if="teamError" class="banner" role="alert">{{ teamError }}</p>
    </section>
    <p v-if="banner" class="banner" role="alert" data-banner>{{ banner }}</p>

    <template v-if="phase === 'team'">
      <section class="card">
        <h3>成员</h3>
        <ul class="people">
          <li v-for="row in members" :key="row.userId" class="person" :data-email="row.email" data-member-row>
            <span class="email">{{ row.email }}</span>
            <select
              v-if="isOwner"
              :key="row.userId + ':' + roleEpoch"
              :value="row.role"
              :disabled="busy"
              :aria-label="row.email + ' 的角色'"
              data-role-select
              @change="onRole(row, $event)"
            >
              <option v-for="opt in roleOptions(row)" :key="opt.value" :value="opt.value">{{ opt.label }}</option>
            </select>
            <span v-else class="role" data-role-label>{{ roleLabel(row.role) }}</span>
            <span v-if="row.userId === meId" class="own">
              <button v-if="isAdmin" type="button" :disabled="busy" data-proxy-models @click="openProxy(row)">
                代配模型
              </button>
              <template v-if="!confirmLeave">
                <button type="button" :disabled="busy" data-leave @click="confirmLeave = true">离开团队</button>
              </template>
              <template v-else>
                <button type="button" class="danger" :disabled="busy" data-leave-confirm @click="leave">确认离开</button>
                <button type="button" :disabled="busy" @click="confirmLeave = false">取消</button>
              </template>
              <template v-if="isOwner">
                <button v-if="!transferOpen" type="button" :disabled="busy" data-transfer @click="transferOpen = true">转移所有者</button>
                <template v-else>
                  <select v-model="transferTarget" :disabled="busy" aria-label="新的所有者" data-transfer-target>
                    <option value="">选一个人</option>
                    <option v-for="m in others" :key="m.userId" :value="m.userId">{{ m.email }}</option>
                  </select>
                  <button type="button" :disabled="busy || !transferTarget" data-transfer-confirm @click="transfer">确认转移</button>
                  <button type="button" :disabled="busy" @click="transferOpen = false">取消</button>
                </template>
              </template>
            </span>
            <span v-else class="own">
              <!-- 代配：主人和管理员能给成员填模型（契约 §6、§9）。 -->
              <button v-if="isAdmin" type="button" :disabled="busy" data-proxy-models @click="openProxy(row)">
                代配模型
              </button>
              <template v-if="isOwner">
                <template v-if="confirmRemove !== row.userId">
                  <button type="button" :disabled="busy" data-remove @click="confirmRemove = row.userId">移除</button>
                </template>
                <template v-else>
                  <button type="button" class="danger" :disabled="busy" data-remove-confirm @click="removeMember(row)">确认移除</button>
                  <button type="button" :disabled="busy" @click="confirmRemove = ''">取消</button>
                </template>
              </template>
            </span>
          </li>
        </ul>
      </section>

      <section class="card">
        <h3>邀请</h3>
        <form v-if="isOwner" class="invite" data-invite-form @submit.prevent="sendInvite">
          <label>邮箱<input v-model="inviteEmail" type="email" required autocomplete="off" data-invite-email /></label>
          <label>角色
            <select v-model="inviteRole" data-invite-role>
              <option value="admin">管理员</option>
              <option value="member">成员</option>
              <option value="viewer">查看者</option>
            </select>
          </label>
          <button type="submit" class="primary" :disabled="busy">邀请</button>
        </form>
        <div v-if="inviteLink" class="link-box" data-invite-result>
          <label>邀请链接
            <input ref="linkEl" readonly :value="inviteLink" data-invite-link />
          </label>
          <button type="button" data-copy @click="copyLink">{{ copied ? '已复制' : '复制' }}</button>
        </div>
        <p v-if="!invites.length" class="muted">还没有邀请。</p>
        <ul v-else class="people">
          <li v-for="row in invites" :key="row.id" class="person" data-invite-row :data-invite-email="row.email">
            <span class="email">{{ row.email }}</span>
            <span class="role">{{ roleLabel(row.role) }}</span>
            <span class="role" data-invite-status>{{ statusLabel(row.status) }}</span>
            <span class="muted">{{ formatWhen(row.expiresAt) }}</span>
            <button v-if="isOwner && row.status === 'pending'" type="button" :disabled="busy" data-revoke @click="revoke(row)">撤销</button>
          </li>
        </ul>
      </section>

      <section v-if="isOwner" class="card danger-zone" data-danger>
        <h3>危险区</h3>
        <p class="muted">归档之后，这个工作区会从切换器里消失。</p>
        <div class="own">
          <button v-if="!confirmArchive" type="button" class="danger" :disabled="busy" data-archive @click="confirmArchive = true">归档这个工作区</button>
          <template v-else>
            <span>归档不能恢复。</span>
            <button type="button" class="danger" :disabled="busy" data-archive-confirm @click="archive">确认归档</button>
            <button type="button" :disabled="busy" @click="confirmArchive = false">取消</button>
          </template>
        </div>
      </section>
    </template>

    <!-- 代配模型（契约 §6）：写进被代配那位自己的用户级表。 -->
    <ModelSlotDialog
      v-if="proxyTarget"
      :title="`代配模型：${proxyTarget.email}`"
      :views="proxyViews"
      :busy="proxyBusy"
      :error="proxyError"
      :catalog="catalogRef?.providers ?? null"
      :gateway-enabled="proxyGatewayEnabled"
      @save="saveProxy"
      @remove="removeProxy"
      @gateway-save="saveProxyGateway"
      @cancel="closeProxy"
    />
  </div>
</template>

<style scoped>
.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.card {
  background: var(--bg-raised);
  border: 1px solid var(--line);
  border-radius: var(--radius-card);
  padding: var(--space-5);
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
h3 { margin: 0; font-size: var(--text-lg); font-weight: 600; }
.people {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
.person {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  align-items: center;
}
.email { font-weight: 600; }
.role, .muted { color: var(--muted); font-size: var(--text-sm); }
.muted { margin: 0; }
.own { display: flex; flex-wrap: wrap; gap: var(--space-2); align-items: center; }
.invite {
  display: grid;
  grid-template-columns: minmax(0, 1.4fr) minmax(8rem, 0.6fr) auto;
  gap: var(--space-3);
  align-items: end;
}
label {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  font-size: var(--text-xs);
  color: var(--ink-soft);
}
input, select {
  width: 100%;
  height: 36px;
  border: 1px solid var(--line-strong);
  border-radius: var(--radius-control);
  padding: 0 var(--space-3);
  background: var(--bg-raised);
  font-size: var(--text-sm);
}
.person select, .own select { width: auto; min-width: 7rem; height: 32px; padding: 0 var(--space-2); }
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
  padding: 0 var(--space-3);
  font-size: var(--text-sm);
  font-weight: 500;
}
button:hover:not(:disabled) { background: var(--hover); }
.primary { border-color: var(--accent); background: var(--accent); color: #fff; }
.primary:hover:not(:disabled) { border-color: var(--accent-ink); background: var(--accent-ink); }
.primary:disabled, button:disabled { opacity: 0.55; }
.danger { border-color: var(--danger); background: var(--bg-raised); color: var(--danger); }
.danger:hover:not(:disabled) { background: var(--danger-soft); }
.banner {
  margin: 0;
  border-radius: var(--radius-control);
  padding: var(--space-2) var(--space-3);
  font-size: var(--text-sm);
  color: var(--danger);
  background: var(--danger-soft);
}
.link-box { display: flex; gap: var(--space-2); align-items: end; }
.link-box label { flex: 1; }
.team-create {
  display: flex;
  gap: var(--space-2);
  align-items: center;
  flex-wrap: wrap;
}
.team-create input { flex: 1; min-width: 10rem; }
.danger-zone { border-color: var(--danger); }
@media (max-width: 720px) {
  .invite { grid-template-columns: 1fr; }
}
</style>
