# 04｜领域模型与术语标准

- 文档状态：Target Contract
- 目标版本：`xrouter/v1`

## 1. 领域对象总图

```text
Client Model ID
      │
      ▼
Route
      │ references
      ▼
Strategy / Smart Policy / Flow
      │ plans
      ▼
Model / Pool
      │ deployed as
      ▼
Target
      │ uses
      ▼
Provider
```

运行时：

```text
Request
→ Features
→ Routing Evidence
→ Decision
→ Execution Plan
→ Attempt
→ Response Evidence
→ Event
```

## 2. Provider

**定义：** 一个具体上游服务账号、Base URL、协议类型和容量域。

```yaml
providers:
  openai-account-a:
    kind: openai
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_ACCOUNT_A_KEY
```

Provider 包含：

```text
├── ID
├── Kind
├── Base URL
├── Credentials Reference
├── Static Headers
├── Protocol Capabilities
├── Transport Policy
├── Capacity Limits
└── Provider-level Failure Domain
```

Provider 不描述模型任务质量。

## 3. Model

**定义：** 与具体账号、URL 无关的逻辑模型能力画像。

```yaml
models:
  strong-reasoning:
    family: reasoning-strong
    capabilities:
      tools: true
      reasoning: true
    quality:
      default: 0.94
      code: 0.97
```

Model 包含：

```text
├── Family
├── Capabilities
├── Context Window
├── Max Output Tokens
├── Task-specific Quality Priors
└── Model-level Uncertainty Prior
```

Model 不包含 API Key、动态负载或具体 Endpoint。

## 4. Target

**定义：** 某个 Model 在某个 Provider 上的具体可调用部署。

```yaml
targets:
  strong-openai-a:
    model: strong-reasoning
    provider: openai-account-a
    upstream_model: gpt-strong
```

Target 包含：

```text
├── Model ID
├── Provider ID
├── Upstream Model ID
├── Pricing
├── Capability Overrides
├── Deployment Failure Domain
└── Initial Runtime Priors
```

Target 是 Scheduler 和 Provider Adapter 的最终执行单位。

## 5. Pool

**定义：** 一组可以共同承担某种角色的 Model 或 Target。

### 5.1 Model Pool

供 Smart Router 选择模型能力：

```yaml
pools:
  strong-code-models:
    type: model
    members:
      - strong-reasoning
      - sonnet-code
```

### 5.2 Deployment Pool

供 Deployment Scheduler 选择具体部署：

```yaml
pools:
  strong-openai-deployments:
    type: target
    members:
      - strong-openai-a
      - strong-openai-b
```

Pool 不等同于 Route。一个 Pool 可以被多个 Route、Policy 或 Flow 复用。

## 6. Route

**定义：** 客户端可见 `model ID` 对应的策略入口。

```yaml
routes:
  xrouter/auto:
    strategy:
      type: smart
      policy: smart-balanced-v1
```

Route 包含：

```text
├── Public Model ID
├── Match Rule
├── Strategy Reference
├── Request Override Policy
└── Optional Route-level Limits
```

Route 不直接保存动态状态。

## 7. Strategy

**定义：** Route 的基本执行类型。

首版标准类型：

```text
direct
smart
flow
passthrough
```

- `direct`：固定 Target / Deployment Pool。
- `smart`：默认选择一个 Model，再选择一个 Target。
- `flow`：执行具名 MoV / Race Flow。
- `passthrough`：按显式 Provider Policy 转发未知模型 ID。

## 8. Policy

**定义：** 可复用的算法参数集合。

```text
Policy Types
├── Feature Profile
├── Scoring Profile
├── Smart Policy
├── Activation Profile
├── Acceptance Profile
├── Scheduler Profile
└── Prompt Profile
```

Policy 是静态配置；不会包含本次请求实际选择结果。

## 9. Flow

**定义：** 具名、版本化的多步骤模型计算算法。

```text
parallel_synthesize_v1
verify_then_escalate_v1
map_reduce_specialists_v1
```

Flow 包含：

```text
├── 类型和版本
├── 角色引用
├── 参数
├── 失败语义
├── Streaming 能力
├── Plan Variants
└── 静态执行上界
```

Flow 由内置 Flow Compiler 转换为 Typed Execution Plan；用户不能任意拼装执行图。

## 10. Request

### 10.1 Raw Request

客户端传入的 OpenAI-style JSON。

### 10.2 Canonical Request

协议层归一化后的内部请求表示：

```text
CanonicalRequest
├── API Kind
├── Public Model ID
├── Messages / Input View
├── Tools
├── Response Format
├── Generation Parameters
├── XRouter Controls
├── Raw Compatible Fields
└── Secret Side Channel
```

Provider Key 等敏感数据不能写入可转发的 Request Body。

## 11. Request Features

**定义：** 对一次请求只提取一次的结构化路由特征。

```text
RequestFeatures
├── Input / Output Token Estimate
├── Message Count
├── Tools / Tool Count
├── Vision
├── JSON / JSON Schema
├── Native Responses Requirement
├── Code / Reasoning / Planning / Writing Signals
├── Complexity
├── Risk / Task Value
├── Latency / Cost Budget
├── Session Key
└── Canonical Prefix Key
```

Feature 不直接选择 Target，只作为 Routing Evidence 的基础。

## 12. Routing Probe

**定义：** 为路由决策获取附加证据的可选步骤。

首版：

```text
Semantic Probe
Router Judge
```

Probe 与回答模型调用分开，拥有独立超时和预算。

## 13. Routing Evidence

**定义：** 路由器可消费的结构化证据。

```text
RoutingEvidence
├── Protocol Evidence
├── Rule Evidence
├── Semantic Evidence
├── Judge Evidence
├── Runtime Health Evidence
├── Affinity Evidence
└── Budget / Capacity Evidence
```

证据可以 `abstain`，不得强制产生虚假分类。

## 14. Decision

**定义：** Planner 对本次请求做出的算法结论。

```text
RouteDecision
├── Matched Route
├── Features
├── Eligible Models / Targets
├── Score Components
├── Selected Model / Pool
├── Planned Probes
├── Fallback Chain
├── Multi-model Activation
└── Explain Reasons
```

## 15. Execution Plan

**定义：** 针对单次请求实例化的有限类型执行计划。

```text
ExecutionPlan
├── Plan ID
├── Runtime Revision
├── Root Node
├── Nodes
├── Budget Envelope
├── Plan Variants
├── Static Bounds
└── Explain Metadata
```

Plan 与 Flow 的区别：

```text
Flow
└── 静态算法模板

Plan
└── 当前请求的具体执行实例
```

## 16. Plan Node

标准节点：

| Node | 含义 |
|---|---|
| `Invoke` | 调用一个 Target、Pool 或 Policy |
| `Select` | 选择 Model / Target |
| `FanOut` | 并行执行多个分支 |
| `Expand` | 受限地生成子任务 |
| `Probe` | 获取路由附加证据 |
| `Judge` | 对模型或答案进行裁判 |
| `Verify` | 判断结果是否合格 |
| `Gate` | 根据证据选择分支 |
| `Reduce` | 综合、选择或合并中间结果 |
| `Race` | 运行多次尝试并选择结果 |
| `Fallback` | 失败或不合格时执行备用计划 |
| `Shadow` | 后台执行，不决定主响应 |
| `Emit` | 生成最终响应 |

## 17. Scheduler

**定义：** 统一管理请求、调用、并发、费用、Deadline 和内存的执行调度器。

Scheduler 不决定模型质量；它只接受 Plan 并决定能否、何时以及使用哪个 Plan Variant 执行。

## 18. Deployment Scheduler

**定义：** 在已选 Model 的 Deployment Pool 中选择具体 Target。

使用：

```text
Priority
Weight
Health
Load
Affinity
Failure Domain
```

## 19. Response Evidence

**定义：** 从一次上游调用中归一化得到的可观察结果。

```text
ResponseEvidence
├── Status / Error Class
├── TTFT / Total Latency
├── Input / Output / Cached Tokens
├── Finish Reason
├── Visible Output Size
├── Tool Calls
├── JSON Validity
├── Guard Results
└── Estimated / Reported Cost
```

## 20. Guard

**定义：** 对 Response Evidence 执行单一可接受性判断的组件。

```text
EmptyOutputGuard
IncompleteGuard
JSONValidityGuard
ToolCallValidityGuard
ReasoningBoundaryGuard
```

Guard 回答“能不能用”；Selector 回答“多个可用结果中哪个好”。

## 21. Affinity

### Sticky Affinity

同一个 Session 优先保持到同一个 Target。

### Prefix Cache Affinity

基于 Canonical Prefix 和真实 Cache Evidence 估计复用上游 Prompt Cache 的价值。

二者必须分开存储和评分。

## 22. Runtime Manifest

**定义：** Panel、CLI 和 Core 共同使用的一版完整运行配置。

Manifest 是发布对象，Runtime Snapshot 是 Core 的编译结果。

## 23. Runtime Revision

**定义：** Manifest、样本、Prompt 和算法配置的一次不可变版本。

所有 Decision、Plan、Attempt 和 Evaluation Event 必须携带 Revision。

## 24. Event

```text
DecisionEvent
└── 为什么选择 Route / Model / Flow

PlanEvent
└── 本次计划的节点、预算和变体

AttemptEvent
└── 每次真实模型调用

EvaluationEvent
└── Primary、候选和 Shadow 的比较结果
```

## 25. Panel、CLI 与 Extension

```text
Panel
└── Web 控制面客户端和存储

CLI
└── 本地和远程控制面客户端

Extension
└── Core 内部受限扩展点，不是独立产品
```

## 26. 禁止混用的术语

```text
Route ≠ Target ≠ Provider
Model ≠ Target
Strategy ≠ Policy ≠ Flow ≠ Plan
Router Judge ≠ Answer Judge ≠ Verifier ≠ Critic
Sticky ≠ Cache Affinity
Prompt Cache ≠ Prefix Cache BK ≠ Response Cache
Scheduler ≠ Router
Panel ≠ Control Plane 全部
```
