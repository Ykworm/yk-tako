// 模型配置面前端纯逻辑的断言（契约 tmp/109-tako-mem/契约-模型配置面.md §1–§8）。
//
// 跑法（Node 内置 test runner，零新依赖）：
//
//   cd yk-tako-eino/web && node --experimental-strip-types --test test/modelSlot.test.ts
//
// 这里只钉三件最容易写错、且写错了当场看不出来的事：
//   ① 密钥的三种含义（留空 = 保留旧密钥 / 填新值 = 换掉 / 勾清掉 = 清掉）；
//   ② 指纹打码（服务端只回指纹，页面上贴的必须是短的，明文永远不进页面）；
//   ③ 生效级别与错误码的人话口径。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { SLOT_META, buildSlotWrite, cascadeFromView, effectiveLine, maskKeyFP, modelsForSlot, slotErrorText } from '../src/modelSlot.ts'
import type { ModelSlotEffective } from '../src/configureApi.ts'

const form = (over: Partial<Parameters<typeof buildSlotWrite>[0]> = {}) => ({
  modelRef: 'openai/gpt-4o',
  baseUrl: 'https://gw.example.com/v1',
  protocol: 'openai',
  apiKey: '',
  clearKey: false,
  providerId: '',
  modelId: '',
  reasoningLevel: '',
  hadKey: true,
  ...over,
})

// 密钥框留空 → 请求体里**没有 apiKey 这个键**。服务端认「缺席 = 保留旧密钥」，
// 所以用户只改地址、不必重填密钥（前端拿不到明文，本来也填不了）。
test('密钥框留空时请求体不带 apiKey（= 保留旧密钥）', () => {
  const body = buildSlotWrite(form())
  assert.equal('apiKey' in body, false)
})

test('填了新密钥就送新值', () => {
  const body = buildSlotWrite(form({ apiKey: 'sk-member-7f3a' }))
  assert.equal(body.apiKey, 'sk-member-7f3a')
})

test('勾了「清掉密钥」就送空串（= 清掉）', () => {
  const body = buildSlotWrite(form({ clearKey: true }))
  assert.equal(body.apiKey, '')
})

test('勾了清掉的时候，填着的值不算数（两个动作互斥）', () => {
  const body = buildSlotWrite(form({ clearKey: true, apiKey: 'sk-member-7f3a' }))
  assert.equal(body.apiKey, '')
})

test('引用与地址去空白，协议原样', () => {
  const body = buildSlotWrite(form({ modelRef: '  deepseek/deepseek-chat  ', baseUrl: ' https://x/v1 ' }))
  assert.equal(body.ref, 'deepseek/deepseek-chat')
  assert.equal(body.baseUrl, 'https://x/v1')
  assert.equal(body.protocol, 'openai')
})

// 指纹是 sha256 前 6 字节的十六进制（12 位）。整串贴在页面上不好看，也没什么用。
test('指纹打码成 头2位…尾4位', () => {
  assert.equal(maskKeyFP('3f2a9c1b8e7d'), '3f…8e7d')
  assert.equal(maskKeyFP('3f2a9c1b8e7d4056'), '3f…4056')
})

test('服务端已经打码过的指纹原样显示', () => {
  assert.equal(maskKeyFP('sk-…9f2c'), 'sk-…9f2c')
})

test('没有密钥时指纹是空串', () => {
  assert.equal(maskKeyFP(''), '')
})

const eff = (level: ModelSlotEffective['level']): ModelSlotEffective => ({
  slot: 'agent',
  level,
  ref: '',
  baseUrl: '',
  protocol: '',
  keyFP: '',
  origin: '',
})

test('生效级别的说法', () => {
  assert.equal(effectiveLine(eff('user')), '当前生效：你自己填的')
  assert.equal(effectiveLine(eff('org')), '当前生效：组织配置的')
  assert.equal(effectiveLine(eff('instance')), '当前生效：实例默认')
  assert.equal(effectiveLine(eff('none')), '当前生效：未配置')
})

test('没有生效信息就不显示那一行', () => {
  assert.equal(effectiveLine(null), '')
})

// message 是服务端给的中文提示，直接弹给用户；只有 121005 补一句「下一步该做什么」。
test('121005 补一句「密钥要重新填一次」', () => {
  assert.match(slotErrorText(121005, '厂商或地址变了'), /密钥要重新填一次/)
})

test('其它码原样透传服务端的话', () => {
  assert.equal(slotErrorText(121002, '模型引用格式不对'), '模型引用格式不对')
})

test('三格的未配置文案是三句不同的话', () => {
  assert.match(SLOT_META['memory.extract'].placeholder, /记忆抽取默认用主模型/)
  assert.notEqual(SLOT_META.agent.placeholder, SLOT_META.embedding.placeholder)
})

// ===== doc/111 级联 =====

const catalog = [
  {
    id: 'deepseek',
    name: 'DeepSeek',
    verified: true,
    protocol: 'openai',
    baseURL: 'https://api.deepseek.com/v1',
    apiKeyEnv: 'DEEPSEEK_API_KEY',
    models: [
      { id: 'deepseek-flash', name: 'DeepSeek Flash', kind: 'chat', vision: true, reasoningValues: ['low', 'high', 'max'] },
      { id: 'text-embedding-x', name: 'Embed X', kind: 'embedding', vision: false },
    ],
  },
  {
    id: 'mimo',
    name: 'Xiaomi MiMo',
    verified: false,
    protocol: 'openai',
    baseURL: 'https://api.xiaomimimo.com/v1',
    apiKeyEnv: 'MIMO_API_KEY',
    models: [{ id: 'mimo-v2.5', name: 'MiMo V2.5', kind: 'chat', vision: false }],
  },
]

const cascadeForm = (over: Partial<Parameters<typeof buildSlotWrite>[0]> = {}) => ({
  modelRef: '',
  baseUrl: '',
  protocol: '',
  apiKey: '',
  clearKey: false,
  providerId: 'deepseek',
  modelId: 'deepseek-flash',
  reasoningLevel: 'low',
  hadKey: true,
  ...over,
})

test('级联选供应商：ref 拼成 供应商/模型，带 providerId 与档位', () => {
  const body = buildSlotWrite(cascadeForm())
  assert.equal(body.ref, 'deepseek/deepseek-flash')
  assert.equal(body.providerId, 'deepseek')
  assert.equal(body.reasoningLevel, 'low')
})

test('不调档位时 reasoningLevel 键整个缺席', () => {
  const body = buildSlotWrite(cascadeForm({ reasoningLevel: '' }))
  assert.equal('reasoningLevel' in body, false)
})

test('自定义（手填引用）不带 providerId', () => {
  const body = buildSlotWrite(cascadeForm({ providerId: '', modelId: '', modelRef: 'openai/gpt-4o' }))
  assert.equal(body.ref, 'openai/gpt-4o')
  assert.equal('providerId' in body, false)
})

test('级联模式下密钥三态不变：留空不带 apiKey', () => {
  const body = buildSlotWrite(cascadeForm())
  assert.equal('apiKey' in body, false)
})

test('modelsForSlot 按格名过滤 kind：embedding 格只列 embedding 模型', () => {
  const chat = modelsForSlot(catalog[0], 'agent')
  assert.deepEqual(chat.map((m) => m.id), ['deepseek-flash'])
  const emb = modelsForSlot(catalog[0], 'embedding')
  assert.deepEqual(emb.map((m) => m.id), ['text-embedding-x'])
  assert.deepEqual(modelsForSlot(null, 'agent'), [])
})

test('cascadeFromView：存着 providerId 直接用它', () => {
  const got = cascadeFromView(
    { ref: 'deepseek/deepseek-flash', baseUrl: '', protocol: '', keyFP: '', providerId: 'deepseek', reasoningLevel: 'max' },
    catalog,
  )
  assert.deepEqual(got, { providerId: 'deepseek', modelId: 'deepseek-flash', reasoningLevel: 'max', custom: false })
})

test('cascadeFromView：没 providerId 但 ref 厂商在目录里 → 进级联', () => {
  const got = cascadeFromView({ ref: 'mimo/mimo-v2.5', baseUrl: '', protocol: '', keyFP: '' }, catalog)
  assert.deepEqual(got, { providerId: 'mimo', modelId: 'mimo-v2.5', reasoningLevel: '', custom: false })
})

test('cascadeFromView：厂商不在目录（自定义地址场景）→ 自定义', () => {
  const got = cascadeFromView({ ref: 'u1a2b3c4d5e6f/my-model', baseUrl: 'https://x/v1', protocol: 'openai', keyFP: '' }, catalog)
  assert.equal(got.custom, true)
  assert.equal(got.providerId, '')
})

test('cascadeFromView：空视图 → 自定义', () => {
  assert.equal(cascadeFromView(null, catalog).custom, true)
})

test('服务端没有 key（hadKey=false）且没填新值：显式送空串——换供应商不撞 121005 误伤', () => {
  const body = buildSlotWrite(cascadeForm({ hadKey: false, providerId: 'mimo', modelId: 'mimo-v2.5' }))
  assert.equal(body.apiKey, '')
  assert.equal(body.providerId, 'mimo')
})

test('服务端有 key（hadKey=true）且没填新值：apiKey 键缺席（保留旧密钥，121005 保护不变）', () => {
  const body = buildSlotWrite(cascadeForm({ hadKey: true }))
  assert.equal('apiKey' in body, false)
})
