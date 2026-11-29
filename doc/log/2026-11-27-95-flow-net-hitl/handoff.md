# 交接：95-flow-net-hitl（Flow 联网 HITL 与输出约束）

性质：交接记录。写于 2026-11-27（活体绿后收口文档／契约）。
任务真源：[施工包（原施工包.md）](./build.md)。本文件只回答「现在到哪了」，不替代施工包。

---

## 0. 一句话状态

**活体 1–8 全绿（PASS=65 FAIL=0）**；`doc/95`／`doc/40`／`doc/README`／`doc/16`／契约用例 99／`contract_test` 业务码已同批落。
剩余可选：硬重启 live5、浏览器接手面板走查；用户验收后按规矩搬 `doc/log/` 并清 `tmp/95-flow-net-hitl/`。

8901 仍是旧构建——别 restart 开发库；验收走隔离 8943。

## 1. 已完成

| 项 | 结论 |
|---|---|
| 隔离实例 | `8943` + fake `8951`，库 `tako_acc_95`；`TAKO_FLOW_ROLE_ADMIN_DSN` 必须指向同一库 |
| 活体 1–8 | `scripts/acceptance/flow_net_hitl_live.sh` PASS=65；证据 `tmp/95-flow-net-hitl/evidence/` |
| live7 | 真接口对本机密钥回 HTTP 404 → 登记回退（降档 + 围栏剥离） |
| 业务码 | `111006`／`120301`–`120303` 进 `auth.go` + `contract_test` + `doc/40` |
| 契约 | `expected.json` 用例 99（core／pg）；`declared_not_asserted` 登记活体；`19v6-04` 散文同批 |
| 真源文档 | `doc/95` 已落地；README + doc/16 基线已回填 |

## 2. 三条红线（不变）

1. 工作树是 Flow v2 引擎**唯一副本**——禁止 `git checkout/restore/clean` 这些未入库文件
2. 8901 旧构建；验收走隔离实例
3. `/api/dev/reset` 封禁

## 3. 可选下一步

```
1. （可选）硬重启 live5：kill 8943 引擎后 GET pending 仍在
2. （可选）浏览器走查接手面板
3. 用户验收 → 施工包原样搬 doc/log/<日>-95-flow-net-hitl/build.md + README；删 tmp/95-flow-net-hitl/
4. 要不要 commit／push 由用户定
```

## 4. go vet 已知噪声

`flow_v2_proxy.go` `sendUpstream` 成功路径故意不 `cancelUpstream`（取消会掐流式 body），与同文件 `ingestCtx` 同款；vet 会报 context leak。降档重试路径已 cancel。

## 5. 派工环境

- cwd `yk-tako-eino/`，Go：`PATH="$HOME/sdk/go1.27.0/bin:$PATH"`
- 禁 commit/push、禁 `/api/dev/reset`、禁改 `mcp.json`
- 活体重跑：见 `tmp/95-flow-net-hitl/start-isolation.sh` + `scripts/acceptance/flow_net_hitl_live.sh`
