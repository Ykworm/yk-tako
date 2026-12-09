// 模型供应商目录的共享装载（doc/111 M7）：「我的模型」三格、组织级两格、代配对话框、
// 「模型供应商」页用的是同一份目录——一次拉取、多处复用，免得每个组件各打一次
// GET /api/providers/catalog（39 家供应商的元数据，不值得重复拉）。
//
// 目录里没有密钥、没有 patches，可以安全地跨组件共享；enabled 列表随租户变，
// 换工作区（租户）后要重拉——调用方在租户切换时调 reload()。
import { ref } from 'vue'
import { getProviderCatalog, type ProviderCatalog } from './configureApi'

const catalog = ref<ProviderCatalog | null>(null)
const loading = ref(false)
let loadedFor = ''

/** 拉一次目录（同租户重复调 = 无操作；force = 强刷，供应商页保存后调）。 */
export async function loadProviderCatalog(tenantId: string, force = false): Promise<ProviderCatalog | null> {
  if (loading.value) return catalog.value
  if (!force && loadedFor === tenantId && catalog.value) return catalog.value
  loading.value = true
  try {
    const res = await getProviderCatalog()
    if (res.ok && res.data) {
      catalog.value = res.data
      loadedFor = tenantId
    }
    return catalog.value
  } finally {
    loading.value = false
  }
}

/** 当前目录（可能还没拉过——组件挂载时先调 loadProviderCatalog）。 */
export function providerCatalog() {
  return catalog
}