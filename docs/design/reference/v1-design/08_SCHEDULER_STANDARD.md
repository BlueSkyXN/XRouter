# 08｜调度、预算与容量标准

- 文档状态：Normative Scheduler Specification
- 目标版本：`xrouter/v1`

## 1. 目标

XRouter 的 Scheduler 不只是限制并发，而是保证：

```text
每个请求的算法计划
├── 有调用上限
├── 有并行上限
├── 有费用上限
├── 有 Deadline
├── 有中间结果内存上限
├── 能根据容量选择 Plan Variant
└── 不让 Shadow / Judge 抢占主调用
```

所有真实 Provider 调用必须经过 Scheduler。Flow、Judge、Race 和 Shadow 不得自行创建无界 goroutine。

## 2. 两级调度

```text
Request Admission Scheduler
└── 管理客户端请求是否进入 Core

Upstream Call Scheduler
└── 管理每一个实际模型调用
```

### 2.1 Request Admission

```text
├── max_inflight_requests
├── queue_capacity
├── queue_timeout
├── access_profile limits
└── request priority
```

### 2.2 Upstream Call Scheduler

```text
├── max_inflight_calls
├── per_provider_inflight
├── per_target_inflight
├── per_request_max_calls
├── per_request_max_parallel
├── cost budget
├── deadline
├── intermediate memory
└── background capacity
```

## 3. Work Class

标准工作类别：

```text
Essential
├── Primary
├── Acting Model
├── Required Reducer
├── Required Verifier
└── Required Fallback

Enhancement
├── Semantic Probe
├── Router Judge
├── Extra Reference
├── Extra Critic
├── Optional Verifier
└── Hedge Attempt

Background
├── Shadow
└── Posthoc Evaluation
```

资源分配优先级：

```text
Essential > Enhancement > Background
```

Background 默认使用 `TryAcquire`；获取不到资源即放弃，不排队阻塞用户请求。

## 4. Budget Envelope

```go
type BudgetEnvelope struct {
    MaxCalls                int
    MaxParallelCalls        int
    MaxEstimatedCostUSD     float64
    MaxIntermediateBytes    int64
    MaxBackgroundCalls      int
    MaxBackgroundBytes      int64
    Deadline                time.Time
}
```

### 4.1 预算来源

优先级：

```text
System Hard Limit
> Access Profile Limit
> Route Limit
> Policy / Flow Limit
> Allowed Request Downshift
> Global Default
```

请求只能收紧预算，不能突破上层硬限制。

### 4.2 调用计数

以下全部计入调用：

```text
Semantic Embedding
Router Judge
Primary
Fallback
Reference
Critic
Verifier
Reducer
Race Attempt
Shadow
Evaluator
```

前台和后台可以分别计数，但二者都必须有上限。

## 5. Queue Standard

### 5.1 队列必须有界

```text
queue_capacity >= 0
queue_timeout >= 0
```

队列满时：

```text
├── 不无限等待
├── 不创建额外 goroutine 堆积
└── 返回明确 overload 错误或选择允许的降级路径
```

### 5.2 队列分类

首版建议：

```text
Foreground Queue
└── Client Requests

Enhancement Queue
└── 可选 Probe / Reference / Hedge

Background Lane
└── TryAcquire，不使用长队列
```

不必在 v1 实现复杂多租户 WFQ，但接口保留 `access_profile_id` 和 `priority`。

## 6. Acquire Contract

```go
type AcquireRequest struct {
    RequestID       string
    AccessProfileID string
    ProviderID      string
    TargetID        string
    WorkClass       WorkClass
    EstimatedCost   float64
    EstimatedBytes  int64
    Deadline        time.Time
}
```

```go
type Lease interface {
    Release(result AttemptSummary)
}
```

Acquire 成功后必须返回 Lease，所有退出路径都要释放。

## 7. 并发层级

```text
Global
└── 所有上游调用总量

Provider
└── 一个账号 / Endpoint 的调用量

Target
└── 一个具体模型部署的调用量

Request
└── 一个用户请求内部的并行量

Background
└── Shadow / Evaluation 独立容量
```

有效并发上限取所有层级最小可用值。

## 8. Cost Reservation

Plan 执行前使用预计费用做软预留：

```text
reserved_cost += estimated_call_cost
```

调用完成后用实际 Usage 校正：

```text
reserved_cost -= estimated_call_cost
actual_cost += reported_or_estimated_cost
```

如果上游不返回 Usage，使用估算值。

超过预算时：

```text
├── 停止可选节点
├── 选择较低成本 Plan Variant
├── 停止继续 Cascade
└── 必需时返回预算耗尽错误
```

已经发出的调用不能通过账面调整撤销，因此 Plan 编译和调用前检查都必须存在。

## 9. Deadline Propagation

所有节点共享请求剩余 Deadline：

```text
node_deadline = min(
    request_deadline,
    node_start + node_timeout
)
```

不得让每个子调用重新获得完整请求超时。

执行前如果：

```text
estimated_remaining_latency > remaining_deadline
```

则：

- 跳过可选节点；
- 选择更快 Plan Variant；
- 或返回 Deadline 不可满足。

## 10. Intermediate Memory Budget

### 10.1 计入内容

```text
Reference raw response
Normalized reference text
Critic output
Planner subtasks
Candidate answers
Vision evidence
Judge input aggregation
```

### 10.2 标准行为

- 每个节点有 `max_output_bytes`；
- 每个 Plan 有 `max_intermediate_bytes`；
- 超出单节点上限时停止读取并标记错误；
- Normalize 后尽快释放完整 Raw Body；
- Reducer 输入必须截断或摘要到配置上限；
- Streaming 主响应不计入长期中间存储，但有首事件缓冲上限。

## 11. Plan Variant Selection

标准 Variant：

```text
full
reduced
single_strong
single_fast
```

### 11.1 选择顺序

```text
1. 尝试 Full
2. 若预算或容量不满足，尝试 Reduced
3. 若仍不满足，尝试 Single Strong
4. 若 Route 允许，再尝试 Single Fast
5. 否则拒绝
```

### 11.2 Variant 不变量

```text
├── 每个 Variant 在配置编译时验证
├── 每个 Variant 有静态上界
├── 不得删除 Result Owner
├── 不得删除安全上必须存在的 Hard Guard
└── 降级原因必须进入 PlanEvent
```

## 12. Deployment Scheduler

### 12.1 选择流程

```text
Eligible Targets
→ Healthy Sticky Check
→ Highest Available Priority Tier
→ Weighted Power-of-Two Choice
→ Lease Acquire
```

### 12.2 Priority

数值越小优先级越高，或使用显式枚举；一旦选定规范不得混用。

高优先级层仍有健康可用容量时，不进入低优先级层。

### 12.3 Weighted Power-of-Two

在同 Priority Tier：

```text
1. 按 Weight 抽取候选 A
2. 按 Weight 抽取候选 B，尽量与 A 不同
3. 比较 Load Index
4. 选择更低者
```

```text
load_index =
    w_inflight × inflight_ratio
  + w_latency  × normalized_p95_latency
  + w_error    × attributable_error_rate
```

默认：

```text
w_inflight = 0.50
w_latency  = 0.30
w_error    = 0.20
```

### 12.4 Soft Affinity

Sticky 或 Cache Affinity 目标只有在以下条件满足时优先：

```text
target eligible
circuit closed
not cooling down
load_ratio <= soft_affinity_load_limit
remaining deadline feasible
```

Affinity 不能绕过容量和健康状态。

## 13. Fallback 与 Failure Domain

Fallback 目标应优先分散：

```text
provider
account
region
endpoint
model_family
custom failure_domain
```

当前 Primary 失败后，下一 Target 的排序增加相关性惩罚。

Provider 429 时优先切换：

```text
不同账号 / 不同 Provider
```

模型内容 Guard 失败时可以选择：

```text
同模型不同 Deployment
或不同 Model Family
```

由 Failure Policy 明确决定。

## 14. Error Classification

```text
ClientError
├── malformed request
├── invalid schema
└── unsupported client field

PolicyError
├── no eligible target
├── budget impossible
└── access denied

ProviderRetryable
├── network
├── timeout
├── 429
├── 5xx
└── premature stream

ProviderNonRetryable
├── upstream 4xx attributable to request/provider contract
└── authentication failure, unless another credential pool is allowed

UnacceptableOutput
├── empty
├── incomplete
├── invalid JSON
├── invalid tool call
└── configured degradation guard
```

错误类别决定是否重试、是否降低可靠性、是否熔断和是否 Fallback。

## 15. Circuit Breaker

标准状态：

```text
Closed
→ Open
→ HalfOpen
→ Closed / Open
```

### 15.1 打开条件

使用可归因失败，避免客户端错误污染。

可以结合：

```text
consecutive failures
rolling failure rate
minimum sample count
```

### 15.2 Half-open

只允许少量 Probe Calls；普通流量不直接涌入。

### 15.3 Scheduler 关系

Open Target 在普通 Deployment Selection 中硬过滤；只有 Half-open Probe 或无其他可用目标且策略明确允许时才尝试。

## 16. Rate Limit 与 Retry-After

Provider 返回 `Retry-After` 时：

```text
├── 记录 Cooldown Until
├── 暂停该 Provider / Credential 的普通调度
├── 允许其他 Failure Domain 接管
└── 不在同一请求中无视时间持续重试
```

首版可以使用静态 RPM / TPM Token Bucket；自适应并发为后续增强。

## 17. Streaming

### 17.1 首事件提交

```text
打开上游流
→ 读取并验证第一个 SSE Event
→ 成功后写客户端响应头
→ 写入首事件
→ 后续透传
```

在首事件前发生失败，可以执行 Fallback；写出后不得切换成第二个完整响应。

### 17.2 Stream Idle Timeout

单独配置：

```text
stream_idle_timeout
```

每次收到有效事件后重置。不能使用普通非流式总超时直接截断长流。

## 18. Cancellation

```text
Client Disconnect
└── Cancel Request Context
    ├── Cancel Essential / Enhancement Calls
    ├── Release Leases
    └── Background 是否继续由 Flow Policy 决定
```

Race Winner 产生后立即取消不再需要的 Attempts。

## 19. Shadow 调度

```text
Background Lane
├── max_inflight
├── max_calls_per_primary_request
├── max_bytes
└── drop_when_busy=true
```

Shadow 失败不得改变主请求状态码。

## 20. 自适应并发路线

v1 首先实现静态限制。

数据稳定后可增加 AIMD：

```text
稳定成功窗口
└── limit = limit + additive_step

429 / overload / latency spike
└── limit = max(min_limit, floor(limit × decrease_factor))
```

该能力必须有独立算法版本和回退到静态限制的开关。

## 21. Scheduler Events

至少记录：

```text
queue_wait_ms
selected_variant
acquire_wait_ms
provider_limit_state
target_limit_state
reserved_cost
actual_cost
calls_planned
calls_executed
calls_dropped
background_dropped
cancellation_reason
```

## 22. 不变量

```text
Scheduler 不变量
├── 所有外部模型调用都必须 Acquire
├── 所有成功 Acquire 都必须 Release
├── Background 不阻塞 Essential
├── 每请求实际调用数不超过 Budget
├── Plan Variant 只能从已编译集合选择
├── Deadline 向全部子调用传播
├── Open Circuit 不参与普通选择
├── Affinity 不绕过容量和健康
└── Client Cancel 释放所有前台资源
```
