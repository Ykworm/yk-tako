# quickjs-patch — 固定构建：QuickJS-WASM + 引擎级 rejection tracker

性质：施工材料（施工包 §4.3 的前置门槛产物）。`vendor/quickjs-patched/dist/` 内是**已构建产物**，
`vendor/quickjs-patch/` 内是**补丁与可重复构建脚本**。

## 为什么需要补丁

施工包 §4.3：未处理 rejection 跟踪是前置门槛。`quickjs-emscripten@0.32.0` 的公开 Runtime API
没有暴露 QuickJS 的 `JS_SetHostPromiseRejectionTracker`（FFI 只绑定 75 个 `QTS_*` 函数，
无此能力）；而实验证明纯 JS 垫片覆盖不了「未 await 的 async 函数 throw」——QuickJS 的
async 结果 Promise 不经 `globalThis.Promise` 构造器创建，`await` 原生 Promise 是 C 层
reaction，JS 层全部不可见。所以必须把引擎级 tracker 暴露出来。

## 补丁内容（interface.c.patch，唯一改动文件）

1. `QTS_NewRuntime` 内对每个 runtime 安装
   `JS_SetHostPromiseRejectionTracker(rt, &qts_promise_rejection_tracker, NULL)`
   —— 恒开，无开关。这颗 WASM 只被 flow-runner 使用（一个 Flow 一个 Node 进程），恒开
   即「暴露该能力」的最小面；不新增导出符号，发布包的 ffi.mjs / index.mjs 原样可用。
2. `qts_promise_rejection_tracker` C trampoline：只把 `is_handled` 一个整数经 EM_JS
   交给宿主，**原始指针不进 JS**。EM_JS 体内用引号键
   `globalThis['takoRejectionCount']`——不带引号的属性访问会被 `--closure 1` 改名
   （实测 `__takoRejectionCount` 被改名成 `Ra`，这是第一次构建失败的原因）。

语义（QuickJS 2025-09-13 的两处调用点，无需改动）：

- `fulfill_or_reject_promise`：Promise 在无 handler 时拒绝 → tracker(`is_handled=0`)；
- `js_promise_resolve_function`：已拒绝未处理的 Promise 之后被注册 handler → tracker(`is_handled=1`)。

宿主侧「当前未处理 rejection 数」= `Σ(is_handled=0) − Σ(is_handled=1)`。
覆盖 await / then / catch / async throw / Promise.race / parallel / pipeline——全部
Promise 机制最终都走这两处。

## 固定版本

| 件 | 版本 / 来源 |
|---|---|
| quickjs-emscripten | v0.32.0，commit `df4efb9ef2cb25c417ecb57986da462d11b244ed` |
| vendored quickjs | 2025-09-13+f1139494（上游 vendor/quickjs，未改动） |
| emscripten | 5.0.1（上游 Makefile 钉版；`./emsdk install 5.0.1 && ./emsdk activate 5.0.1`） |
| 已构建产物 | `../quickjs-patched/dist/`（emscripten-module.mjs + .wasm，本机实测构建） |

## 重建步骤

```bash
git clone https://github.com/justjake/quickjs-emscripten
cd quickjs-emscripten && git checkout df4efb9ef2cb25c417ecb57986da462d11b244ed
./vendor/quickjs-patch/build.sh . ../quickjs-patched/dist   # 路径按实际仓库调整
```

`build.sh` 内含版本断言（HEAD SHA、emcc 5.0.1、interface.c 干净）。
重建产物与 `vendor/quickjs-patched/dist/` 的差异只允许为 0（同版本 emcc 同旗标同源码）；
如上游换版，先改方案再重建，不得静默换二进制。

## 已实证的行为（2026-11-21，scratch/tracker-verify.mjs）

- 未 await 的 async 函数 throw → tracker(`0`)，当前未处理数 +1；
- `await` 包在 try/catch 的业务失败 → 拒绝先报 `0`、await 注册后报 `1`，净值 0（不误报）；
- 裸 `Promise.reject()` 未收拢 → `0`；之后 `.catch` → `1`，净值归 0；
- `Promise.race` 已定局后输家拒绝 → 无事件（race 结果已 fulfilled，引擎语义正确）；
  未收拢的输家 Promise 由 guest 跟踪层按 pendingCount 处理（见 runner.mjs / guest.mjs）。

runner（`runner.mjs`）在模块实例化前安装 `globalThis.takoRejectionCount`，
每步排空作业后读净未处理数，进 step 契约字段 `unhandledRejections`。
