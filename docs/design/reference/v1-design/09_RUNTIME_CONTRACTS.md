# 09｜Runtime Manifest、Admin API 与事件合约

- 文档状态：Normative Contract Specification
- Contract Version：`xrouter.contract/v1`

## 1. 目标

Panel、CLI、自动化工具和 Core 不应依赖彼此的内部实现，而应通过三类稳定契约协作：

```text
Runtime Manifest
└── 一版完整运行配置

Admin API
└── 校验、规划、预览、发布、回滚和状态

Event Schema
└── 决策、计划、调用和评测证据
```

## 2. Runtime Manifest

### 2.1 作用

Runtime Manifest 是可发布、可版本化、可回滚的配置对象。

```text
Panel Draft
→ Canonical Runtime Manifest
→ Core Validate / Compile
→ Runtime Snapshot
```

Manifest 不保存运行时动态健康数据。

### 2.2 顶层结构

```yaml
schema_version: xrouter/v1
revision: runtime-20260903-001
metadata: {}
server: {}
auth: {}
limits: {}
providers: {}
models: {}
targets: {}
pools: {}
feature_profiles: {}
scoring_profiles: {}
acceptance_profiles: {}
activation_profiles: {}
scheduler_profiles: {}
smart_policies: {}
flows: {}
routes: {}
samples: {}
prompts: {}
state: {}
telemetry: {}
```

### 2.3 Revision

Revision 应由内容计算，不只依赖用户输入名称：

```text
revision_digest = SHA256(
    canonical_manifest
    + sample_index_revision
    + prompt_revision
    + compiler_version
)
```

Panel 可以显示人类可读名称，但 Core 使用 Digest 确认实际内容。

### 2.4 Secret

Manifest 只允许保存 Secret Reference：

```yaml
api_key_env: OPENAI_API_KEY
```

不得把真实 Provider Key 写入：

```text
Runtime Manifest
Panel Event
Explain Output
Plan Event
```

## 3. Manifest 生命周期

```text
Draft
→ Validated
→ Published
→ Superseded
```

可选状态：

```text
Rejected
```

### 3.1 Draft

Panel 本地可编辑对象，不应被 Core 数据面使用。

### 3.2 Validated

通过 Panel 基础校验和 Core `validate`，但尚未发布。

### 3.3 Published

Core 已成功编译并切换该 Revision。

### 3.4 Superseded

曾发布，但已被新 Revision 替代，可用于 Rollback。

## 4. Core Snapshot 发布合约

```text
PUT Runtime Manifest
→ Decode
→ Validate
→ Compile
→ Build Snapshot
→ Atomic Swap
→ Return Active Revision
```

若任一步失败：

```text
active snapshot unchanged
```

Core 必须保留最后一次有效 Snapshot；Panel 不在线时继续运行。

## 5. Admin API

Admin API 与 Public `/v1` API 分离，建议使用独立监听地址或至少独立鉴权。

### 5.1 基础端点

```text
POST /admin/v1/validate
POST /admin/v1/plan
POST /admin/v1/preview
PUT  /admin/v1/runtime
GET  /admin/v1/runtime
GET  /admin/v1/runtime/status
POST /admin/v1/runtime/rollback
GET  /admin/v1/events
GET  /admin/v1/providers/status
```

### 5.2 `validate`

输入：Runtime Manifest。

输出：

```json
{
  "valid": true,
  "diagnostics": [],
  "compiled_summary": {
    "routes": 12,
    "models": 5,
    "targets": 8,
    "flows": 10,
    "max_flow_calls": 8
  }
}
```

不得执行 Probe 或 Provider 调用。

### 5.3 `plan`

输入：Manifest Revision + OpenAI-style Request。

行为：

```text
纯静态规划
不运行 Embedding
不运行 Router Judge
不调用回答模型
不更新状态
```

输出：Features、基础候选、Planned Probes、Plan Skeleton 和静态上界。

### 5.4 `preview`

输入：Manifest Revision + Request + Probe Policy。

行为：

```text
可以运行 Semantic Probe
可以运行 Router Judge
不调用回答模型
不更新 Health / Sticky / Affinity
```

输出完整 Route Decision 和 Execution Plan。

### 5.5 `runtime apply`

输入：完整 Manifest，不接受零散字段 Patch 直接修改在线对象。

返回：

```json
{
  "active_revision": "...",
  "previous_revision": "...",
  "compiled_at": "..."
}
```

### 5.6 `rollback`

输入目标 Revision；Core 重新校验并编译，不直接恢复旧内存对象。

## 6. Public API 与 Admin API 边界

```text
Public API
├── 处理用户模型请求
├── 高并发
└── 只读取 Active Snapshot

Admin API
├── 低并发
├── 修改 Runtime
├── Preview
└── 查看管理状态
```

Panel 不得代理 Public API 流量。

## 7. Request Control Contract

Public Request 的 `xrouter` 控制字段必须由 Route 级白名单约束。

允许的典型控制：

```text
objective
deadline_hint
cost_budget_downshift
candidates_subset
multi_model_downshift
cache_hint
trace
```

高风险控制默认关闭：

```text
route override
target override
provider credential override
flow override
shadow target override
```

请求只能选择配置允许范围的子集，不能扩展权限。

## 8. Event Schema

### 8.1 Event Envelope

```json
{
  "schema": "xrouter.event/v1",
  "event_id": "evt_...",
  "event_type": "decision",
  "timestamp": "2026-09-03T12:00:00Z",
  "request_id": "xr_...",
  "runtime_revision": "...",
  "access_profile_id": "default",
  "payload": {}
}
```

所有 Event 必须包含：

```text
schema
event_id
event_type
timestamp
request_id
runtime_revision
```

## 9. DecisionEvent

记录为什么生成该计划。

```text
DecisionEvent
├── incoming_model
├── matched_route
├── mode
├── feature summary
├── eligibility summary
├── rule evidence
├── semantic evidence
├── judge evidence
├── candidate score components
├── selected model/pool
├── fallback chain
├── activation result
├── selected flow
└── reason codes
```

禁止默认记录完整 Prompt；可以记录不可逆摘要、Token 数和显式允许的短片段。

## 10. PlanEvent

记录计划本身：

```text
PlanEvent
├── plan_id
├── flow_id
├── variant
├── nodes
├── dependencies
├── max_calls
├── max_parallel
├── max_intermediate_bytes
├── estimated_cost
├── deadline
└── degradation reason
```

## 11. AttemptEvent

每次真实外部调用产生一条 AttemptEvent：

```text
AttemptEvent
├── plan_id
├── node_id
├── attempt_index
├── work_class
├── model_id
├── target_id
├── provider_id
├── failure_domain
├── queue_wait_ms
├── ttft_ms
├── duration_ms
├── status
├── error_class
├── usage
├── estimated_cost
├── reported_cost
├── finish_reason
├── guard_results
└── cancellation_reason
```

## 12. EvaluationEvent

用于 Shadow、Judge Select、Verifier 和后续离线评测：

```text
EvaluationEvent
├── primary_result_id
├── candidate_result_ids
├── evaluator
├── rubric
├── scores
├── selected_result
├── confidence
└── reason codes
```

v1 可以只输出事件，不要求自动形成最终质量分。

## 13. Event Sink

```go
type EventSink interface {
    WriteBatch(context.Context, []Event) error
}
```

首版内置：

```text
Structured Log Sink
JSONL Sink
Memory Ring Buffer
HTTP Sink to Panel
Prometheus Aggregate Sink
```

Event 写入不得阻塞主响应：

- 使用有界缓冲；
- 缓冲满时按优先级丢弃；
- Attempt / Decision 可优先于 Evaluation；
- 丢弃量必须有指标。

## 14. Panel Store

Panel 首版使用 SQLite 存储：

```text
runtime_revisions
drafts
providers
models
targets
pools
policies
flows
samples
prompts
jobs
events
```

Core 不依赖 SQLite 才能运行。

## 15. Sample Contract

```yaml
sample_id: architecture-001
split: train
text: "分析系统模块边界和迁移风险"
labels:
  complexity: complex
  task_type: architecture
  risk: normal
embedding:
  profile: embedding-default-v1
  dimension: 1024
  vector_ref: ...
```

- `train` 样本进入 Semantic Index；
- `eval` 样本不进入检索索引；
- 文本、标签或 Embedding Profile 变化必须重建样本 Revision。

## 16. Prompt Contract

```yaml
prompt_id: router-judge-v1
role: router_judge
version: 1
variables:
  - request_summary
  - features_json
  - candidates_json
max_rendered_bytes: 32KiB
content: |
  ...
```

Prompt 必须有版本和变量白名单。

## 17. Capability Contract

Provider Adapter 和 Target 必须声明协议能力：

```text
chat_completions
responses
stateful_responses
anthropic_messages
streaming
tools
vision
json_object
json_schema
reasoning
```

协议转换需声明：

```text
lossless
lossy
unsupported
```

Planner 在调用前据此完成 Eligibility。

## 18. CLI Contract

CLI 支持本地和远程两种模式：

```text
Local
└── 直接读取 Manifest，复用 Core Kernel

Remote
└── 调用 Admin API
```

CLI 不实现算法副本。

## 19. Contract Versioning

```text
Runtime Manifest：schema_version
Admin API：URL /admin/v1
Event：xrouter.event/v1
Flow：flow_id_v1
Algorithm：algorithm_id_v1
Prompt：prompt_id-v1
```

不兼容变化必须提升版本。

## 20. 最小兼容承诺

首个正式发布前可以破坏性调整；一旦发布 `v0.1.0`：

```text
├── Runtime Manifest v1 字段不能静默改变语义
├── Event v1 必填字段保持兼容
├── Public Flow ID 行为按版本固定
├── Admin API v1 返回结构保持向后兼容
└── 旧 Revision 必须能够被明确拒绝或迁移，不能误解释
```
