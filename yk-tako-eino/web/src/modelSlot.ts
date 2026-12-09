// 模型配置面（doc/109 第一包 M4）的前端纯逻辑：显示口径、写入体拼装、错误码口径。
//
// 单独一个模块有两个理由：
//   ① 一处定义、三处复用——「我的模型」标签页、组织级那两格、代配对话框都从这里取口径，
//      免得同一个词在三处写成三种说法；
//   ② 脱离浏览器跑断言（web/test/modelSlot.test.ts）——「密钥留空 = 保留旧密钥」这条规矩
//      是这份契约里最容易写错的一处，它必须能被机器钉住。
//
// 形状的来源：tmp/109-tako-mem/契约-模型配置面.md（§1 视图、§3 生效、§4 写入、§8 错误码）；
// doc/111 加级联（providerId → 模型 → 档位）与目录类型。

import type { CatalogModel, CatalogProvider, ModelSlotEffective, ModelSlotName, ModelSlotView, ModelSlotWrite } from './configureApi'

/** 三格的展示名与「没配」时的那句话（契约 §9）。 */
export const SLOT_META: Record<ModelSlotName, { title: string; placeholder: string }> = {
  agent: {
    title: '主模型',
    placeholder: '未配置（用工作区的默认模型）',
  },
  'memory.extract': {
    title: '记忆抽取模型',
    placeholder: '未配置（记忆抽取默认用主模型）',
  },
  embedding: {
    title: 'embedding 模型',
    placeholder: '未配置（记忆检索只用词面，不做向量）',
  },
}

/** 三格的固定顺序（契约 §2：agent → memory.extract → embedding）。 */
export const SLOT_ORDER: ModelSlotName[] = ['agent', 'memory.extract', 'embedding']

/** 生效级别的人话（契约 §3 的 level）。 */
export const EFFECTIVE_LEVEL_TEXT: Record<ModelSlotEffective['level'], string> = {
  user: '你自己填的',
  org: '组织配置的',
  instance: '实例默认',
  none: '未配置',
}

/**
 * 指纹打码。服务端给的是短指纹（sha256 前 6 字节的十六进制），整串贴在页面上不好看；
 * 服务端自己打码过（带 … 的）就原样显示。
 */
export function maskKeyFP(fp: string): string {
  const s = (fp || '').trim()
  if (!s) return ''
  if (s.includes('…')) return s
  if (s.length <= 6) return s
  return s.slice(0, 2) + '…' + s.slice(-4)
}

/** 编辑态里那份表单。 */
export type SlotForm = {
  /** 模型的引用，写法是「厂商/模型」。 */
  modelRef: string
  baseUrl: string
  protocol: string
  /** 用户新填的密钥明文——**只在这一处存在**，离开页面就没了。 */
  apiKey: string
  /** 勾上 = 明确要清掉服务端那把密钥。 */
  clearKey: boolean
  /** 级联选的供应商（doc/111）；空串 = 自定义（手填引用）。 */
  providerId: string
  /** 级联选的模型 id（不含厂商前缀）。 */
  modelId: string
  /** 思考档位；空串 = 不调。 */
  reasoningLevel: string
  /**
   * 服务端这一格此刻有没有自己的密钥（视图 keyFP 非空）。
   * 没有时「保留旧密钥」是无的放矢——显式送空串（清掉），
   * 免得换供应商/换厂商时被 121005 误伤（121005 保护的是真实存在的旧 key）。
   */
  hadKey: boolean
}

/**
 * 把表单拼成请求体（契约 §4 / §7）：
 *   - 密钥框没动过 → apiKey 这个键**整个不出现在请求体里** = 保留旧密钥；
 *   - 填了新值 → 送新值；
 *   - 勾了「清掉密钥」→ 送空串 = 清掉；
 *   - 服务端本来就没有 key（hadKey=false）且没填新值 → 显式送空串：
 *     与「保留」同效（没有可保留的），但换厂商时不会撞 121005 的误伤；
 *   - 级联选了供应商 → ref = providerId + "/" + modelId，并带 providerId；
 *     自定义（providerId 空）→ ref 取手填的 modelRef，不带 providerId；
 *   - 档位非空才带 reasoningLevel（空串 = 不调，键缺席）。
 *
 * 为什么不能把旧密钥填回输入框：前端永远拿不到明文（服务端只回指纹），
 * 把掩码当值送回去，服务端会当成一把新密钥存下来（或者直接被 121005 拒掉）。
 */
export function buildSlotWrite(form: SlotForm): ModelSlotWrite {
  const out: ModelSlotWrite = {
    ref: form.providerId ? `${form.providerId}/${form.modelId.trim()}` : form.modelRef.trim(),
    baseUrl: form.baseUrl.trim(),
    protocol: form.protocol,
  }
  if (form.providerId) out.providerId = form.providerId
  if (form.reasoningLevel) out.reasoningLevel = form.reasoningLevel
  const key = form.apiKey.trim()
  if (form.clearKey) {
    out.apiKey = ''
  } else if (key) {
    out.apiKey = key
  } else if (!form.hadKey) {
    out.apiKey = ''
  }
  return out
}

// ===== 级联（doc/111）=====

/** 这一格该列哪种模型：embedding 格只列 embedding 模型，其余格只列对话模型。 */
export function modelsForSlot(provider: CatalogProvider | null | undefined, slotName: ModelSlotName): CatalogModel[] {
  if (!provider) return []
  const want = slotName === 'embedding' ? 'embedding' : 'chat'
  return (provider.models || []).filter((m) => (m.kind || 'chat') === want)
}

/** 按 id 找目录里的一家。 */
export function providerById(catalog: CatalogProvider[] | null | undefined, id: string): CatalogProvider | null {
  if (!catalog || !id) return null
  return catalog.find((p) => p.id === id) ?? null
}

/**
 * 从存着的那一格推出级联的初始三格：
 *   - 有 providerId → 直接用它（级联存的）；
 *   - 没有但 ref 的厂商前缀在目录里 → 用它（手填的 ref 也能进级联）；
 *   - 都不沾 → 自定义（手填引用）。
 * 模型 id 取 ref 斜线后那段；档位取存着的 reasoningLevel。
 */
export function cascadeFromView(
  view: ModelSlotView | null,
  catalog: CatalogProvider[] | null | undefined,
): { providerId: string; modelId: string; reasoningLevel: string; custom: boolean } {
  const ref = (view?.ref || '').trim()
  const slash = ref.indexOf('/')
  const vendor = slash > 0 ? ref.slice(0, slash) : ''
  const modelId = slash > 0 ? ref.slice(slash + 1) : ''
  const reasoningLevel = view?.reasoningLevel || ''
  if (view?.providerId) {
    return { providerId: view.providerId, modelId, reasoningLevel, custom: false }
  }
  if (vendor && providerById(catalog, vendor)) {
    return { providerId: vendor, modelId, reasoningLevel, custom: false }
  }
  return { providerId: '', modelId: '', reasoningLevel: '', custom: true }
}

/** 「当前生效：…」那一行。 */
export function effectiveLine(eff: ModelSlotEffective | null | undefined): string {
  if (!eff) return ''
  return `当前生效：${EFFECTIVE_LEVEL_TEXT[eff.level] ?? eff.level}`
}

/**
 * 失败时给用户看的那句话。
 *
 * message 是服务端给的中文提示（契约 §8），**直接弹给用户**——这里只在一个码上补一句
 * 「下一步该做什么」，因为 121005 的下一步跟别的错不一样：厂商或地址改了，旧密钥就不能再沿用，
 * 用户得把密钥重新填一次。其余码不加工：拆 message 句子来判断原因是这个项目明令禁止的做法。
 */
export function slotErrorText(code: number, message: string): string {
  const base = (message || '').trim() || '请求失败'
  if (code === 121005) return `${base}（厂商或地址改了，密钥要重新填一次）`
  return base
}
