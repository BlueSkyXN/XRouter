# 07｜MoV 与 Race Flow 合约标准

- 文档状态：Normative Flow Specification
- 目标版本：`xrouter/v1`
- 当前对照：`main@61db4db`

## 1. 合约原则

公开 Flow 名称表达 XRouter 的算法观点，继续保留；内部通过 Flow Compiler 转换为 Typed Execution Plan。

```text
Public Flow ID
→ Flow-specific Validation
→ Plan Template
→ Static Bounds
→ Scheduler
→ Common Executor
```

用户不能直接配置任意 Plan Graph。

每个 Flow 必须定义：

```text
├── Purpose
├── Required Inputs
├── Plan Shape
├── Result Owner
├── Failure Semantics
├── Partial Semantics
├── Streaming Semantics
├── Static Bounds
├── Plan Variants
└── Explain Fields
```

## 2. 通用 Flow 配置

```yaml
flows:
  example-v1:
    type: ...
    timeout: 30s
    budget:
      max_calls: 4
      max_parallel: 3
      max_intermediate_bytes: 4MiB
      max_estimated_cost_usd: 0.10
    variants:
      - full
      - reduced
      - single_strong
```

通用失败模式：

```text
fail_flow
continue_partial
fallback_flow
single_model_fallback
abstain
```

## 3. `parallel_synthesize_v1`

### 3.1 目的

多个独立 Reference 从不同角度分析同一请求，由唯一 Reducer 综合最终答案。

```text
Request
├── Reference A
├── Reference B
└── Reference C
        │
        ▼
     Reducer
        │
        ▼
      Final
```

### 3.2 必需配置

```yaml
references:
  candidates: [...]
  minimum: 2
  maximum: 3
  selection: diversity_aware
minimum_successes: 2
reducer:
  target: ...
  prompt: ...
```

### 3.3 标准语义

- Reference 默认无 Tool-call 权限；
- Reducer 是唯一 Final Writer；
- Reference 输出作为低权限参考数据传入 Reducer；
- 达到 `minimum_successes` 后是否继续等待由 `wait_policy` 决定；
- `allow_partial` 不再使用，统一为 `minimum_successes`。

### 3.4 Reference 多样性

选择时优先：

```text
不同 Model Family
不同 Provider / Failure Domain
不同 Task Strength
较低输出相关性先验
```

### 3.5 静态上界

```text
max_calls = maximum_references + 1 reducer + optional final verifier
max_parallel = maximum_references
```

### 3.6 Streaming

Reference 阶段不流式返回用户；可选只让 Reducer 阶段流式。

### 3.7 当前版本迁移

从 `moa.go` 迁移。保留 Reference + Aggregator 主链，增加 Quorum、多样性和统一 Scheduler。

## 4. `parallel_judge_select_v1`

### 4.1 目的

多个 Candidate 独立生成完整答案，由 Answer Judge 选择最佳结果。

```text
Candidate A ─┐
Candidate B ─┼── Blind Judge ──> Selected Answer
Candidate C ─┘
```

### 4.2 必需配置

```yaml
candidates:
  minimum: 2
  maximum: 3
judge:
  target: ...
  rubric: ...
return_mode: select_raw | select_and_polish
```

### 4.3 标准语义

- Candidate 在 Judge 输入中使用匿名 ID；
- Candidate 顺序按 Request ID 稳定打乱，减少位置偏差；
- Judge 只能选择已成功 Candidate；
- Judge 必须返回选择、置信度和 reason codes；
- 低置信度时按配置：返回基础排名首位、运行第二 Judge 或进入 Polisher。

### 4.4 静态上界

```text
max_calls = max_candidates + 1 judge + optional second judge + optional polisher
max_parallel = max_candidates
```

### 4.5 Streaming

默认不支持；因为最终答案在 Judge 完成前未知。

### 4.6 当前版本迁移

保留 `movParallelJudgeSelect` 思路，替换“Judge 失败即首个可用答案”的隐式行为为明确策略。

## 5. `best_of_n_self_consistency_v1`

### 5.1 目的

对同一问题生成多个独立样本，按归一化结果和一致性选择答案。

```text
N_min Samples
    │
    ▼
Normalize / Cluster
    │
    ├── agreement high → stop
    └── agreement low  → generate more until N_max
```

### 5.2 必需配置

```yaml
sample_policy:
  target_or_pool: ...
  n_min: 2
  n_max: 5
  temperature: 0.7
normalizer:
  type: exact | json | numeric | semantic | code
consensus:
  threshold: 0.75
disagreement:
  action: aggregate | escalate | fail
```

### 5.3 标准语义

- 不再默认转为普通 MoA；
- 首先生成 `n_min`；
- 一致度达到阈值后提前停止；
- 结构化任务优先使用确定性 Normalizer；
- 语义聚类仅作为文本任务备选；
- 代码任务可接入 parse / compile / test Guard，但不由 Core 执行任意项目命令，除非外部受控验证器提供结果。

### 5.4 静态上界

```text
max_calls = n_max + optional escalation/reducer
max_parallel = configured batch size
```

### 5.5 当前版本迁移

当前 Best-of-N 复制 Target 后进入 MoA；v1 改为真正的一致性算法。

## 6. `propose_critique_revise_v1`

### 6.1 目的

先产出 Draft，再由一个或多个 Critic 形成结构化问题清单，最后由 Reviser 修订。

```text
Proposer
   │
   ▼
Draft
├── Correctness Critic
├── Completeness Critic
└── Feasibility Critic
        │
        ▼
    Issue Merger
        │
        ▼
      Reviser
        │
        ▼
 Optional Verifier
```

### 6.2 必需配置

```yaml
proposer: ...
critics:
  minimum_successes: 1
  maximum: 3
  roles: [...]
issue_merger:
  mode: deterministic | model
reviser: ...
```

### 6.3 Critic 输出 Schema

```json
{
  "issues": [
    {
      "dimension": "correctness",
      "severity": "high",
      "location": "...",
      "description": "...",
      "suggestion": "..."
    }
  ]
}
```

### 6.4 标准语义

- Critic 失败不得静默当作空批评；
- 未达到 `minimum_successes` 时按显式 Failure Policy；
- Issue Merger 去重、排序、限制数量；
- Reviser 接收原请求、Draft 和合并后的 Issues；
- 默认不把所有 Critic 原文直接拼进 Reviser。

### 6.5 静态上界

```text
max_calls = 1 proposer + max_critics + optional model merger + 1 reviser + optional verifier
```

### 6.6 Streaming

可选只在 Reviser 阶段流式。

## 7. `serial_chain_relay_v1`

### 7.1 目的

多个角色按固定阶段接力，每一阶段有明确输入输出契约。

```text
Stage A → Stage B → Stage C → Final
```

### 7.2 必需配置

```yaml
stages:
  - id: draft
    target_or_policy: ...
    input_contract: original_request
    output_contract: draft_v1
  - id: review
    target_or_policy: ...
    input_contract: original_plus_previous
    output_contract: reviewed_draft_v1
```

### 7.3 标准语义

- 每个 Stage 只读取契约允许的输入；
- 不自动累计全部历史原文；
- 每阶段有输出大小和 Token 上限；
- Stage 失败行为必须显式：停止、跳过、Fallback 或返回上一阶段。

### 7.4 静态上界

```text
max_calls = stage_count + per-stage configured fallback upper bound
max_parallel = 1
```

### 7.5 Streaming

仅最后阶段可流式。

## 8. `map_reduce_specialists_v1`

### 8.1 目的

Planner 将大任务拆成受限子任务，不同 Specialist Policy 处理，Reducer 汇总。

```text
Planner
   │
   ▼
Structured Subtasks
├── Specialist A
├── Specialist B
└── Specialist C
        │
        ▼
      Reducer
```

### 8.2 必需配置

```yaml
planner:
  target_or_policy: ...
  schema: subtasks_v1
expand:
  max_subtasks: 6
  max_depth: 1
  allowed_specialist_policies: [...]
reducer:
  target_or_policy: ...
```

### 8.3 Planner 输出 Schema

```json
{
  "subtasks": [
    {
      "id": "architecture",
      "goal": "分析模块边界",
      "task_type": "architecture",
      "required_capabilities": ["reasoning"],
      "max_output_tokens": 1200
    }
  ]
}
```

### 8.4 标准语义

- Planner 不得直接指定任意 Provider 或 Credential；
- Specialist 只能从允许 Policy 中选择；
- `max_depth=1`，首版禁止递归 Map-Reduce；
- 子任务数量、总调用数、总输出必须有硬上限；
- Reducer 是唯一 Final Writer。

### 8.5 静态上界

```text
max_calls = 1 planner + max_subtasks + 1 reducer + optional verifier
max_parallel = max_subtasks
```

### 8.6 当前版本迁移

当前该 Flow 直接复用 Parallel Synthesize；v1 必须完整重写。

## 9. `verify_then_escalate_v1`

### 9.1 目的

先走成本较低或默认主路，Verifier 判断结果，失败或无法判断时升级。

```text
Primary
   │
   ▼
Verifier
├── pass    → Emit Primary
├── fail    → Escalation Plan
└── abstain → Configured Policy
```

### 9.2 Verifier 输出

```json
{
  "verdict": "pass|fail|abstain",
  "confidence": 0.82,
  "dimensions": {
    "correctness": 0.84,
    "completeness": 0.77,
    "format": 1.0
  },
  "issues": []
}
```

### 9.3 标准语义

- `abstain` 必须明确处理；
- Verifier 网络失败不等于 pass；
- Escalation 可以指向 Target、Smart Policy 或另一 Flow；
- 是否把 Primary Answer 传给升级路径由 `context_mode` 决定。

```text
fresh_retry
└── 不传旧答案

improve_previous
└── 传入旧答案和 Verifier Issues
```

### 9.4 静态上界

由 Primary Plan、Verifier 和 Escalation Plan 的上界组合计算。

### 9.5 Streaming

默认不支持完整主响应流式，因为返回前需要 Verifier。可配置跳过 Verifier 的 Streaming Variant。

## 10. `cascade_budget_v1`

### 10.1 目的

按成本或能力阶梯逐级尝试，只有结果未达到 Acceptance 才升级。

```text
Stage 1 Cheap
→ Accept?
→ Stage 2 Mid
→ Accept?
→ Stage 3 Strong
```

### 10.2 必需配置

```yaml
stages:
  - target_or_policy: cheap
    acceptance_profile: normal-v1
    context_mode: fresh_retry
  - target_or_policy: mid
    acceptance_profile: stronger-v1
    context_mode: fresh_retry
  - target_or_policy: strong
    context_mode: improve_previous
cumulative_budget: ...
```

### 10.3 标准语义

- 每一级都计入累计费用、调用和 Deadline；
- 默认事实、代码和推理任务使用 `fresh_retry`，降低锚定；
- 写作和编辑任务可使用 `improve_previous`；
- 最后一阶段失败的返回策略必须显式。

### 10.4 静态上界

```text
max_calls = Σ stage plan max_calls
max_parallel = max(stage max_parallel)
```

## 11. `dual_path_tool_acting_v1`

### 11.1 目的

保持唯一 Acting Model 的工具调用所有权，同时允许旁路 Observer 检查。

```text
Actor Request / Tool Calls / Final
                  │
                  └── Observer / Evaluation
```

### 11.2 标准语义

```text
Actor
├── 唯一可生成可执行 tool_call
├── 保持工具会话连续性
└── 负责最终回答

Observer
├── 只读取请求和 Actor 输出
├── 不生成会被执行的 tool_call
├── 默认不修改主响应
└── 可生成 EvaluationEvent
```

Core 不执行实际外部工具；工具由调用 XRouter 的 Agent/Client 执行。

### 11.3 Observer 模式

```text
posthoc
└── 主响应后异步运行

observe_before_emit
└── 可在 Emit 前检查，但不能修改工具状态
```

### 11.4 Streaming

Actor 可以正常流式；Posthoc Observer 不阻塞。

## 12. `shadow_evaluation_v1`

### 12.1 目的

主路正常返回，后台执行 Shadow 计划并生成评测数据。

```text
Primary → Emit
    └── Background Shadow → EvaluationEvent
```

### 12.2 标准语义

- Shadow 不影响主响应；
- Shadow 使用 Background Scheduler Lane；
- 容量不足时可丢弃；
- 同一个 Shadow Node 和 Target 只执行一次；
- 必须保存标准化输出摘要、Usage、Latency 和 Result ID；
- 是否运行 Evaluator 由独立策略决定。

### 12.3 静态上界

Background Calls 单独计算，不占前台 `max_calls` 时也必须受 `max_background_calls` 限制。

### 12.4 Streaming

主路可正常 Streaming；Shadow 强制非流式或独立消费完整结果。

## 13. Race Family

Race 是跨 Flow 可复用原语，也可以通过公开 Route 暴露。

### 13.1 Acceptance 与 Selection

```text
Acceptance
└── 结果是否可用

Selection
└── 多个可用结果中选哪个
```

### 13.2 模式

```text
parallel
└── 同时启动全部 Attempts

hedged
├── 先启动 Primary
├── 超过 hedge_delay 再启动备用
└── 第一个 Acceptable 返回

serial_escalation
└── 当前结果被 Guard 拒绝后启动下一 Attempt
```

### 13.3 Selector

```text
first_success
first_acceptable
best_score
judge_after_race
```

默认推荐：

```text
hedged + first_acceptable
```

### 13.4 Guards

```text
HTTPStatusGuard
EmptyOutputGuard
IncompleteGuard
MinVisibleTokensGuard
JSONValidityGuard
ToolCallValidityGuard
StreamFirstEventGuard
ReasoningBoundaryGuard
ProviderAnomalyGuard
```

### 13.5 Reasoning Boundary

保留当前公式作为版本化 Guard：

```text
boundary = start + step × k
```

它只能作为风险信号，不得声称证明上游降质原因。

### 13.6 Current Race IDs

```text
parallel_race_max_output_v1
boundary_guard_race_v1
effort_ladder_race_v1
serial_boundary_escalate_v1
```

继续保留；另可实现现有文档已保留设计的：

```text
hedged_first_acceptable_v1
judge_after_race_v1
```

## 14. Plan Variant 标准

每个高成本 Flow 至少允许定义：

```text
full
reduced
single_strong
```

可选：

```text
single_fast
```

Variant 必须由 Flow Compiler 显式生成，Scheduler 不得临时随意删除语义关键节点。

## 15. Explain 标准

Flow Explain 至少包含：

```text
flow_id
variant
activation_reason
planned_nodes
planned_calls
max_parallel
minimum_successes
result_owner
failure_policy
streaming_mode
budget
```

## 16. Flow 变更规则

下列变化必须创建新 Flow 版本：

```text
├── 执行拓扑
├── Result Owner
├── Failure / Partial 语义
├── Judge / Verifier Schema
├── Streaming 语义
├── 最大调用数计算方式
└── 默认上下文传递模式
```
