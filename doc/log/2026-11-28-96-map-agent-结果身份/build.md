> 性质：**施工记录**（施工包原样归档，冻结；只回答「当时怎么施工的」，与 `doc/NN` 冲突以 `doc/NN` 为准）。
> 状态：以同目录 `README.md` 与代码为准；结论提炼见 [README.md](README.md)。
> 结果：✅ 已落地（2026-11-28）：doc/92 §8 修订 + 校验修复入 commit `5848add`；`flowhost`／`runengine` 单测绿；主库 `flow_agent_calls` 可见同日 map 组（call_seq 2–5，seq 1 为规划 agent）。
> 未做项：施工包 §8 活体的独立取证文件未单独留档（tmp/96 仅含施工包本身）；上述主库行可作旁证。
> 归档：2026-11-29 自 `tmp/96-map-agent-结果身份` 搬入；相对链接已按新位置校正。

---

# 施工包：map_agent 结果带调用身份 + 组内序号校验修复

> 性质：施工材料（不入库）。点头后一次施工；验收后按 AGENTS.md「施工包与留档」搬进 `doc/log/`。
> 日期：2026-11-28
> 关联真源：现行 [doc/92](../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 8 节（将被本任务修订）；病灶复现 flow `fl_01M8GB9NE18AQ5D0PBKEVZK485` / `fl_01M8G7KA9R93QX0VCJ8XJBTRJ2`

## 1. 背景与完整业务链路

用户写 `/flow` 脚本：先 `agent()` 规划主题，再 `map_agent(prompts, …)` 并行调研。

期望链路：

```text
用户发 /flow 目标
  → 规划 run 写出 Starlark 并 start_flow
  → Driver 起 Host
  → Host：agent() 规划（execution 序号 1）成功
  → Host：map_agent 发整组 call（序号 2,3,4）
  → Driver 受理、并发跑 researcher
  → Host 按输入下标拿到每项结果（每项能认出是哪一次调用）
  → 脚本汇总，写 result
```

现状：规划成功后，Host 发出 `items.seq = 2,3,4` 的 call 帧；读帧校验误要求 `items.seq = 1,2,3`，判非法并杀 Host；Driver 异常退出；监督器只留下 `driver_exited_abnormally`。并行调研一行都建不出来。

## 2. 病灶（具体失败故事）

1. **序号校验与生成规则打架（必挂）**  
   - 生成（`flowhost.mapAgentBuiltin`）：`startSeq = totalCalls+1`，items 为 execution 连续号。  
   - 校验（`validateFlowHostOutputFrame`）：写死 `item.Seq == i+1`（组内从 1 数）。  
   - 受理（`acceptFrame`）：正确要求 `item.Seq == frame.Seq+i`。  
   - 结果：开场就是 `map_agent` 能过；**先 agent 再 map_agent 必挂**——用户两次实跑都是这条路径。

2. **返回值没有调用身份（产品选择）**  
   现行 doc/92 第 8 节：`map_agent -> [值, …]`，纯内容列表。协议层有 `callId/seq`，进 Starlark 前被剥掉。脚本只能靠下标认人。用户要求改成「结果自带身份」，与「并发完成用身份认人」的自然逻辑一致。  
   （doc/90 曾写过带身份的结果对象，但已被 doc/92 整篇取代且从未落地；本次是在 doc/92 上显式修订，不是偷偷复活 doc/90 的 `strict`／多版本复用。）

## 3. 范围与非目标

**做：**

1. 修复组内 call 帧校验：与 `acceptFrame` 一致，`item.Seq == frame.Seq + i`（且 `frame.Seq >= 1`，组内递增无空洞）。
2. 修订 doc/92 第 8 节与规划提示词：`map_agent` 成功时返回**结果对象列表**（仍按输入顺序排列，下标可继续用；身份字段可打印／对账）。
3. Host 实现按新契约组装返回值；单测覆盖「先 agent 再 map_agent」。
4. 协议错误杀 Host 时，尽量把真实原因写进 execution（避免再只剩 `driver_exited_abnormally` 空壳）——能做则做，作为同包观测修补，不另开产品能力。

**不做：**

- 不引入 doc/90 的 `strict`／`optional`／跨版本 `originCallId`／`rev`。
- 不改「任一项失败即停脚本、后续调用不创建」的 doc/92 失败语义。
- 不改 `agent()` 默认仍返回纯值（与现行 doc/92 一致）；只有 `map_agent` 改对象列表。
- 不改 Driver↔Host 帧字段集合（仍用现有 `callId`／`seq`）；只改 Host 交给 Starlark 的值形状。
- 不自动重跑用户已失败的 Flow；修复后用户新开或从恢复路径再跑。

## 4. 已拍定的设计选择

| 项 | 选择 | 依据 |
|---|---|---|
| 校验公式 | `item.Seq == frame.Seq + i` | 与 `acceptFrame`、Host 生成一致；复现证据 |
| `map_agent` 返回 | `[结果对象, …]`，长度 = `len(prompts)`，**按下标与输入对齐** | 用户要身份认人；保留下标方便写汇总 |
| 结果对象字段（成功） | `callId`（字符串）、`callSeq`（int）、`agent`、`key`、`label`、`value`（原纯值） | 身份够用；`value` 仍是业务结果 |
| 任一项失败 | 仍抛错停脚本，不返回部分列表 | doc/92 第 8 节失败即停，本包不改 |
| `agent()` | 仍返回纯值 | 本包只改 map；避免无必要扩大面 |

成功项在 Starlark 里的形状（示意，非已验收字节）：

```python
{
    "callId": "fc_…",
    "callSeq": 2,
    "agent": "researcher",
    "key": "",
    "label": "",
    "value": <原子代理输出的原值>,
}
```

脚本迁移：

```python
# 旧（纯值）
drafts = map_agent(prompts, agent="researcher", concurrency=4)
summaries.append(drafts[i])

# 新
drafts = map_agent(prompts, agent="researcher", concurrency=4)
summaries.append(drafts[i]["value"])
# 需要认人时：drafts[i]["callId"] / drafts[i]["callSeq"]
```

## 5. 现有代码接缝与施工面

| 面 | 路径 | 改什么 |
|---|---|---|
| 校验 | `internal/runengine/flow_v2_process.go` `validateFlowHostOutputFrame` | 组 item：`Seq == frame.Seq+i`；禁止组内 `Prompt` 非空等既有规则保留 |
| 返回组装 | `internal/flowhost/runtime.go` `mapAgentBuiltin` / `performCall` | 成功项打成 dict（含 callId：来自 Accepted／CallResult 帧） |
| 规划提示 | `internal/runengine/flow_tools.go` `flowPlanningPrompt` | 写明返回对象、用 `["value"]` 取正文 |
| 真源 | `doc/92` 第 8 节；同批 `doc/README.md` + `doc/16` | 契约与能力表 |
| 测试 | `flow_v2_process_test.go`、`flowhost`／`flow_v2_host_test.go` | ① agent 后再 map_agent 帧能通过 Decode；② 返回对象字段；③ 下标与 callSeq 对齐 |

`performCall` 今日只把 `Value` 放进 `pending.values[seq]`。需要同时记住该 seq 的 `callId`（Accepted 或 CallResult 已有），在 `mapAgentBuiltin` 组装对象；`agent()` 路径仍只返回 `value`。

## 6. 契约（必须保持／变更）

**保持：**

- Driver↔Host 控制帧：`call` / `accepted` / `call_result` 字段不改。
- 失败即停；全组落定才返回。
- 列表顺序 = 输入 `prompts` 顺序。

**变更：**

- `map_agent` 的 Starlark 返回类型：`[值]` → `[结果对象]`。
- doc/92 第 8 节签名与说明文案；规划模型系统提示同步。

**HTTP／帧对外 API：** 无变更（脚本结果形状变了，但 Flow HTTP 信封与 execution 帧 kind 词表不变）。

## 7. 临时实现

无。

## 8. 测试与活体完成线

**确定性：**

1. `DecodeFlowHostOutputFrame`：先占用 seq=1 的语义下，组帧 `frame.Seq=2, items.seq=2,3,4` 必须成功；`items.seq=1,2,3` 且 `frame.Seq=2` 必须失败。
2. Host 会话：`agent` 一次成功后再 `map_agent` 三项，返回 3 个对象，`callSeq` 为 2/3/4，`value` 与输入顺序一致，`callId` 非空。
3. 既有「开场即 map_agent」用例仍绿（seq 1..n）。
4. `go test ./internal/runengine`、`go test ./internal/flowhost`；改了提示词相关则含 flow tools 侧测试若有。

**活体（开发库或隔离实例）：**

1. 与用户同构脚本：先规划 3 主题再 `map_agent(..., concurrency=4)`，执行进入并行调研且 `flow_agent_calls` 出现 seq 2/3/4，不再在 phase「动态轮2」后立刻 `driver_exited_abnormally`。
2. 跑通或明确失败在子代理业务／模型层（有 `error_code`／`error_message` 真文案），而不是空壳 driver_exited。

**机器验收命令（交付证据）：**

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/flowhost ./internal/runengine -count=1
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine ./internal/flowhost
# 活体：记录 flowId、events 中 call_started≥4（1 规划 + 3 调研）或等价证据
```

**文档收尾：** 改 doc/92 第 8 节；同批更新 `doc/README.md` 与 `doc/16`；跑 `scripts/check-master-plan.sh`。

## 9. 禁止事项

- 不许只改校验、不改返回契约却声称「已按身份模型交付」。
- 不许把 doc/90 的 strict／复用／rev 整包搬回。
- 不许用假数据 UI 验收；以 PG events／calls 与 Host 单测为准。
- 不许调 `DELETE /api/dev/reset` 清开发库。
- 不自动 commit／push。

## 10. 开发完成后必须交付的证据

1. 上述 `go test`／`go vet` 输出。  
2. 活体：flowId + `flow_events`／`flow_agent_calls` 摘要（证明 map 组已受理）。  
3. doc/92、README、doc/16  diff 说明。  
4. 若观测修补未做：在汇报里写明仍可能在其它路径看到 `driver_exited_abnormally`，并给出条件。
