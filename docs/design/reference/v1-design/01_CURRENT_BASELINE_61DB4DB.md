# 01｜当前版本基线：main@61db4db

- 文档状态：Current Fact
- 仓库：`BlueSkyXN/XRouter`
- 基线提交：`61db4db6052b78c3a3c44a7d70d700e9947ead0e`
- 提交时间：2026-08-01
- 发布状态：尚无正式 GitHub Release

## 1. 当前产品形态

```text
仓库形态
├── 一个 Go module
├── 一个 xrouter binary
├── 一个 Docker image
├── 一个 config.example.json
├── 根目录 package main
├── 单进程内存状态
└── GitHub Actions CI / Release Packaging
```

当前公开 API：

```text
POST /v1/chat/completions
POST /v1/responses
GET  /v1/models
GET  /healthz
GET  /metrics
GET  /debug/prefix-cache  # server.debug=true 时
```

## 2. 当前代码结构

```text
main.go
└── CLI 参数、LoadConfig、HTTP 启动、信号处理

server.go
├── Server 装配
├── API 路由
├── API Key 鉴权
├── /healthz
├── /metrics
└── /v1/models

router.go
├── Chat / Responses Handler
├── model ID 分派
├── Route 解析
├── Request Override 应用
├── dry-run
├── direct / auto / moa / mov 分派
└── fallback

auto.go
├── 请求文本提取
├── Complexity 估算
├── Tools / JSON / Vision 判断
├── Hard Filter
├── Keyword Rule
└── Weighted Scoring

judge.go
└── Router Judge 真实模型调用

provider.go
├── Target / Provider 解析
├── 请求转换
├── 非流式调用
├── Streaming 调用
└── Fallback

responses.go
├── Native Responses
├── Responses → Chat Shim
└── Chat → Responses 包装

moa.go
├── Reference 并行调用
├── Aggregator Prompt
└── Aggregator 调用

mov.go
├── Flow 字符串分派
├── Parallel Judge Select
├── Best-of-N
├── Propose / Critique / Revise
├── Serial Chain
├── Verify Then Escalate
├── Cascade Budget
├── Dual Path
└── Shadow Evaluation

race.go
├── Race Plan
├── Parallel Attempts
├── Fastest Acceptable
├── Output / Reasoning / Boundary 评分
└── Race Metadata

listeners.go
├── Shadow goroutine
├── Serial Listener
└── Listener Metadata

metrics.go
├── Prometheus 指标
├── Success EWMA
├── Latency EWMA
├── Consecutive Failures
└── CircuitOpenUntil

prefix_cache.go
├── Prefix Hash
├── Target Affinity Entry
├── Cached Token Evidence
└── TTL / Eviction

sticky.go
└── Session → Target 内存粘滞
```

## 3. 当前真实能力

### 3.1 基本成立

```text
路由
├── Exact Route
├── Prefix Route
├── Configured Target ID
├── Default Route
└── Explicit Unknown Model Policy

单模型
├── Direct Alias
├── Smart Router
├── Hard Capability Filters
├── Weighted Candidate Ordering
├── Retryable Fallback
└── Direct Streaming

辅助信号
├── Keyword Rules
├── Sticky Session
├── Prefix Cache BK
├── Router Judge
└── Runtime Health Adjustment

协议
├── Chat Completions
├── Native Responses
├── Chat-based Responses Shim
└── Tool Call 基础转换

多模型
├── Parallel Synthesize
├── Parallel Judge Select
├── Verify Then Escalate
├── Cascade Budget
├── Propose / Critique / Revise
├── Serial Chain Relay
├── Best-of-N 外形
├── Shadow / Listener
└── Race / Boundary Guard
```

### 3.2 名称存在，但实现仍是简化版

| Flow | 当前实现事实 | 目标差距 |
|---|---|---|
| `best_of_n_self_consistency_v1` | 多次调用后转为 MoA 聚合 | 缺少答案归一化、一致性和自适应提前停止 |
| `map_reduce_specialists_v1` | 直接复用 `parallel_synthesize` | 没有 Planner、Subtask、Specialist 分派 |
| `dual_path_tool_acting_v1` | 单 Actor 调用，Listener 由通用后处理执行 | 没有明确的 Tool-call Owner 合约和 Observer 模式 |
| `shadow_evaluation_v1` | 后台发请求并记录状态、延迟 | 没有保存 Shadow Output 和 Evaluation Event |
| `propose_critique_revise_v1` | 单 Draft、单 Critic、单 Reviser | 缺少多 Critic、问题合并和 Critic 失败语义 |

## 4. 当前架构优势

```text
值得保留
├── Go-only 单二进制
├── Direct Alias 不改 Prompt 的明确边界
├── Smart Router 默认单目标
├── Exact Route 优先于 Prefix Route
├── Unknown Model Passthrough 显式配置
├── Responses Shim 明确声明边界
├── Prefix Cache 不保存原始 Prompt
├── Race 只使用可观察信号
├── 非流式响应大小有上限
├── Streaming 开始写出后不拼接第二错误对象
└── CI 已覆盖 format / vet / test / race / smoke / package / Docker
```

## 5. 当前确定问题

### P0-1：dry-run 与 Router Judge 耦合

当前候选评分过程可以直接调用 Router Judge，因此“只做路由规划”不天然等于零外部调用。

目标修复：

```text
plan
└── 零外部调用

preview
└── 可运行 Semantic / Judge Probe，但不调用回答模型
```

### P0-2：Shadow Evaluation 可能重复发起 Shadow

`shadow_evaluation_v1` 内部调用 Shadow，通用成功后处理又会调用一次 Shadow。

目标修复：Shadow 只能由统一的 Plan Node / Executor 负责，每个计划节点只执行一次。

### P0-3：Responses 消息数组的正文提取不完整

当前通用文本提取对嵌套 `input[].content[]` 的递归处理不足，会影响：

```text
Complexity
Keyword Rules
Router Judge Prompt
Prefix Key
Smart Routing
```

### P1-1：`prefix_cache.weight` 与实际评分权重重复

当前配置同时存在 Route Prefix Cache Weight 和 Smart Weights Cache；实际评分主要消费后者。

### P1-2：MoV 只做通用字段校验

不同 Flow 的必要字段没有在启动时按 Flow 合约严格校验。

### P1-3：`allow_partial=false` 语义不明确

当前只在全部 Reference 失败时拒绝，不能表达“必须全部成功”或“至少成功 N 个”。

### P1-4：Critic 失败后仍可能继续 Reviser

当前 Propose / Critique / Revise 没有完整 Critic 失败策略。

### P1-5：没有服务级 Scheduler

```text
当前只有
├── 单个 MoA 的局部 semaphore
├── 单个 Race 的局部 semaphore
└── 独立 Shadow goroutine

当前缺少
├── 全局模型调用并发
├── Provider / Target 并发
├── 每请求调用上限
├── 费用预算
├── 中间结果内存预算
└── Background 独立容量
```

### P1-6：Metrics 与动态路由状态混合

Prometheus、健康状态、延迟、连续失败和熔断共享同一结构和锁。

### P1-7：Provider 行为可能依赖 Provider ID

特定协议行为应由 `provider.kind` 决定，而不是 Provider 配置名称是否恰好等于 `openai` 或 `openrouter`。

## 6. 当前配置模型

当前顶层：

```text
server
├── listen
├── request_timeout_ms
├── body limits
└── debug

auth
request_overrides
routing
prefix_cache
providers
targets
routes
```

当前 `RouteConfig` 同时容纳：

```text
target / candidates / fallbacks
objective / weights / rules
sticky / prefix cache / judge
references / aggregator / flow / stages
race / shadow / listeners
```

这使 Route 成为宽泛联合体，也是后续迁移首先需要处理的结构问题。

## 7. 当前运行状态边界

```text
当前内存状态
├── Metrics
├── Target Health
├── Circuit Open Time
├── Sticky Sessions
└── Prefix Cache Entries
```

特点：

- 重启即清空；
- 多实例不共享；
- 当前适合单实例或入口层会话粘滞部署；
- v1 不要求立即引入 Redis，但需要把状态接口拆开。

## 8. 当前版本迁移原则

```text
保留行为
├── Public API 主路径
├── Direct Alias 语义
├── Smart Router 单目标语义
├── 当前公开 Flow ID
├── Race / Boundary Guard 概念
├── Prefix Hash Only
└── CI / Release 能力

允许破坏性调整
├── 配置 Schema
├── 内部包结构
├── Admin API
├── RouteConfig 结构
├── Event Schema
└── Panel 接口
```

当前尚未正式发布，因此 v1 不需要长期维护旧配置兼容；可以提供一次性迁移命令，但新 Runtime 只维护一种正式配置模型。
