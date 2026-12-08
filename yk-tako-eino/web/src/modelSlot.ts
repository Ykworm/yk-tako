// 模型配置面（doc/109 第一包 M4）的前端纯逻辑：显示口径、写入体拼装、错误码口径。
//
// 单独一个模块有两个理由：
//   ① 一处定义、三处复用——「我的模型」标签页、组织级那两格、代配对话框都从这里取口径，
//      免得同一个词在三处写成三种说法；
//   ② 脱离浏览器跑断言（web/test/modelSlot.test.ts）——「密钥留空 = 保留旧密钥」这条规矩
//      是这份契约里最容易写错的一处，它必须能被机器钉住。
//
// 形状的来源：tmp/109-tako-mem/契约-模型配置面.md（§1 视图、§3 生效、§4 写入、§8 错误码）。

import type { ModelSlotEffective, ModelSlotName, ModelSlotWrite } from './configureApi'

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
}

/**
 * 把表单拼成请求体（契约 §4 / §7）：
 *   - 密钥框没动过 → apiKey 这个键**整个不出现在请求体里** = 保留旧密钥；
 *   - 填了新值 → 送新值；
 *   - 勾了「清掉密钥」→ 送空串 = 清掉。
 *
 * 为什么不能把旧密钥填回输入框：前端永远拿不到明文（服务端只回指纹），
 * 把掩码当值送回去，服务端会当成一把新密钥存下来（或者直接被 121005 拒掉）。
 */
export function buildSlotWrite(form: SlotForm): ModelSlotWrite {
  const out: ModelSlotWrite = {
    ref: form.modelRef.trim(),
    baseUrl: form.baseUrl.trim(),
    protocol: form.protocol,
  }
  const key = form.apiKey.trim()
  if (form.clearKey) {
    out.apiKey = ''
  } else if (key) {
    out.apiKey = key
  }
  return out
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
