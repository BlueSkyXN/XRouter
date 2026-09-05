# 03｜XRouter v1 目标架构

- 文档状态：Target Design
- 目标版本：`xrouter/v1`
- 当前对照：`main@61db4db`

## 1. 最终产品结构

```text
XRouter
├── XRouter Core
│   └── 算法规划、调度和模型请求数据面
│
├── XRouter Panel
│   └── 可选算法控制面
│
├── xrouter CLI
│   └── 本地和远程管理入口，随 Core 发布
│
├── Runtime Contracts
│   ├── Runtime Manifest
│   ├── Admin API
│   └── Event Schema
│
└── Typed Extensions
    ├── ProviderAdapter
    ├── RoutingProbe
    ├── ResponseGuard
    └── EventSink
```

部署制品：

```text
xrouter
└── Core 服务 + CLI 子命令

xrouter-panel
└── Control Plane API + Web UI + SQLite
```

首个正式版本不建设独立 Lab、Worker、Operator 或动态插件运行时。

## 2. 总体架构图

```text
                           XRouter Panel
┌──────────────────────────────────────────────────────────────┐
│ Web UI + Control Plane API + SQLite                          │
│                                                              │
│ Resources / Policies / Flows / Samples / Prompts             │
│ Validate / Plan / Preview / Publish / Rollback               │
│ Decision / Attempt / Runtime Status                          │
└────────────────────────┬─────────────────────────────────────┘
                         │ Runtime Manifest / Admin API
                         ▼
                           XRouter Core
┌──────────────────────────────────────────────────────────────┐
│ Public API                                                   │
│ ├── /v1/chat/completions                                     │
│ ├── /v1/responses                                            │
│ └── /v1/models                                               │
│                         │                                    │
│                         ▼                                    │
│ Protocol Adapter                                             │
│                         │                                    │
│                         ▼                                    │
│ Route Resolver                                               │
│              ┌──────────┴───────────┐                        │
│              ▼                      ▼                        │
│      Direct Fast Path         Request Analyzer               │
│                                      │                       │
│                                      ▼                       │
│                              Optional Routing Probes          │
│                              ├── Semantic Probe              │
│                              └── Router Judge                │
│                                      │                       │
│                                      ▼                       │
│                               Policy Finalizer               │
│                              ├── Model Selection             │
│                              ├── Fallback Planning           │
│                              ├── MoV Activation              │
│                              └── Enhancement Planning        │
│                                      │                       │
│                                      ▼                       │
│                            Typed Execution Plan               │
│                                      │                       │
│                                      ▼                       │
│                           Budget-aware Scheduler              │
│                                      │                       │
│                                      ▼                       │
│                               Plan Executor                  │
│                                      │                       │
│                                      ▼                       │
│                           Deployment Scheduler               │
│                                      │                       │
│                                      ▼                       │
│                              Provider Adapter                │
│                                      │                       │
│                                      ▼                       │
│                                  Upstream                    │
└────────────────────────┬─────────────────────────────────────┘
                         │
                         ▼
                         Runtime Evidence
┌──────────────────────────────────────────────────────────────┐
│ Health / Breaker / Load / Sticky / Cache Affinity            │
│ DecisionEvent / PlanEvent / AttemptEvent / EvaluationEvent   │
└──────────────────────────────────────────────────────────────┘
```

## 3. Core 的内部边界

Core 分为两个逻辑层，但保持一个进程：

```text
Algorithm Kernel
└── 决定本次请求应执行什么计算

Execution Runtime
└── 在资源约束下执行该计算
```

### 3.1 Algorithm Kernel

```text
Algorithm Kernel
├── Config Compiler
├── Runtime Catalog
├── Route Resolver
├── Request Analyzer
├── Feature Rules
├── Routing Probe Planner
├── Smart Router
├── Prefix Affinity
├── Multi-model Activation
├── Flow Compiler
├── Guard Planner
├── Fallback Planner
└── Typed Plan Compiler
```

Kernel 的纯度约束：

```text
允许
├── 读取 Runtime Snapshot
├── 读取只读 Runtime State Snapshot
├── 计算特征、分数和 Plan
└── 生成 Explain / Trace

禁止
├── 调用 Provider
├── 调用 Embedding
├── 调用 Router Judge
├── 启动 goroutine
├── 修改健康状态
├── 修改 Affinity
└── 启动 Shadow
```

Embedding 和 Router Judge 是 Plan 中的 Probe 节点，不是 Planner 内的隐藏副作用。

### 3.2 Execution Runtime

```text
Execution Runtime
├── Public API
├── Admin API
├── Request Admission
├── Scheduler
├── Plan Executor
├── Deployment Scheduler
├── Provider Adapters
├── Streaming
├── Runtime State
└── Event Dispatcher
```

## 4. 三种运行模式

| 模式 | Semantic Probe | Router Judge | 回答模型 | 状态更新 | 用途 |
|---|---:|---:|---:|---:|---|
| `plan` | 否 | 否 | 否 | 否 | 零副作用静态规划 |
| `preview` | 可选 | 可选 | 否 | 否 | 完整路由预览 |
| `execute` | 按策略 | 按策略 | 是 | 是 | 正常模型请求 |

### 4.1 `plan`

```text
Request
→ Decode
→ Analyze
→ Static Routing
→ Planned Probes
→ Execution Plan Skeleton
```

输出必须说明哪些 Probe 在真实执行时会运行，但自身不运行这些 Probe。

### 4.2 `preview`

```text
Request
→ Analyze
→ Probe Execution
→ Finalize
→ Full Execution Plan
```

不调用最终回答模型，不更新 Health、Sticky、Affinity 或 Evaluation。

### 4.3 `execute`

执行完整 Plan，并产生运行证据。

## 5. 两阶段路由

```text
第一阶段：Model Routing
└── 选择哪类模型能力适合当前任务

第二阶段：Deployment Routing
└── 选择该模型的具体 Provider、账号和 Endpoint
```

### 5.1 Model Routing 主要信号

```text
├── Task Type
├── Complexity
├── Quality Prior
├── Capabilities
├── Context Window
├── Cost / Latency Class
└── Risk
```

### 5.2 Deployment Routing 主要信号

```text
├── Provider Health
├── Current Load
├── Priority / Weight
├── Price
├── Latency Distribution
├── Session Affinity
├── Prefix Cache Affinity
└── Failure Domain
```

这两个步骤不能继续全部压在当前 Target Score 中。

## 6. Direct Fast Path

Direct Route 必须拥有独立快路径：

```text
Decode
→ Exact Route
→ Target / Deployment
→ Provider Adapter
→ Stream / Response
```

默认不进入：

```text
Feature Rules
Semantic Probe
Router Judge
MoV Activation
Prefix Affinity Lookup
```

Route 显式开启的基础 Fallback、Auth、Limits 和 Telemetry 仍然生效。

Direct 不得改写：

```text
messages
input
instructions
tools
tool_choice
response_format
generation parameters
```

只允许：

- 删除 XRouter 私有字段；
- 替换上游 `model`；
- 添加 Provider 静态 Header 和兼容字段；
- 执行明确的协议适配。

## 7. Typed Execution Plan

公开配置使用具名 Route、Policy 和 Flow；内部统一生成有限类型的 Plan。

```text
PlanNode
├── Invoke
├── Select
├── FanOut
├── Expand
├── Probe
├── Judge
├── Verify
├── Gate
├── Reduce
├── Race
├── Fallback
├── Shadow
└── Emit
```

每个 Plan 必须在执行前得出：

```text
最大调用数
最大并行数
最大中间结果大小
预计费用范围
预计延迟范围
Streaming 兼容性
必需节点和可选节点
Plan Variants
```

用户不能通过配置任意拼装 DAG。只有内置且版本化的 Flow Compiler 可以生成 Plan。

## 8. Scheduler 与 Deployment Scheduler 分工

```text
Scheduler
└── 管理请求和模型调用资源

Deployment Scheduler
└── 在已选模型或 Deployment Pool 中选择具体 Target
```

### Scheduler

```text
├── Request Queue
├── Global Call Limit
├── Provider Limit
├── Target Limit
├── Per-request Call Budget
├── Cost Budget
├── Deadline
├── Memory Budget
├── Work Priority
└── Plan Degradation
```

### Deployment Scheduler

```text
├── Eligibility
├── Priority Tier
├── Soft Affinity
├── Weighted Power-of-Two Choice
├── Load Index
└── Failure-domain-aware Fallback
```

## 9. Runtime Snapshot

Panel 或 YAML 产生的 Runtime Manifest 不直接成为在线可变对象。

```text
Runtime Manifest
→ Strict Decode
→ Normalize
→ Validate
→ Compile
→ Immutable Runtime Snapshot
→ Atomic Swap
```

每个请求开始时读取一次 Snapshot；同一请求执行期间不切换版本。

```text
Request A → Revision 41
Request B → Revision 42
```

所有事件必须记录 Revision。

## 10. 运行状态

静态配置与动态状态严格分离：

```text
Static Runtime Snapshot
├── Routes
├── Models
├── Targets
├── Pools
├── Profiles
├── Flows
└── Limits

Dynamic State
├── Health
├── Breaker
├── Load
├── Sticky
├── Cache Affinity
└── Evaluation Evidence
```

v1 默认使用内存状态，不强制 Redis。

## 11. Panel 与 Core 的关系

```text
Panel
├── 编辑 Draft
├── 构建样本索引
├── 调用 Core Validate / Plan / Preview
├── 生成 Runtime Revision
├── 发布 Manifest
└── 查看 Events

Core
├── 再次严格校验 Manifest
├── 编译 Snapshot
├── 原子切换
└── 独立处理 /v1 请求
```

Panel 停止时，Core 继续使用最后一次有效 Runtime。

## 12. 目标代码布局

```text
cmd/
├── xrouter/
└── xrouter-panel/

internal/
├── contract/
├── core/
│   ├── config/
│   ├── catalog/
│   ├── protocol/openai/
│   ├── routing/
│   ├── probe/
│   ├── affinity/
│   ├── guards/
│   ├── flow/
│   ├── plan/
│   ├── scheduler/
│   ├── executor/
│   ├── deployment/
│   ├── provider/
│   ├── state/
│   ├── telemetry/
│   └── server/
│
├── controlplane/
│   ├── api/
│   ├── store/
│   ├── revisions/
│   ├── samples/
│   ├── prompts/
│   ├── jobs/
│   └── events/
│
└── cli/

extensions/builtin/
web/panel/
schema/
config/
algorithms/
examples/
docs/
tests/
```

## 13. 不变量

```text
架构不变量
├── Core 不依赖 Panel 才能启动
├── Panel 不实现路由算法副本
├── CLI 和 Panel 使用同一 Admin API
├── 任何上游调用都经过 Scheduler
├── 任何 Flow 都能计算静态上界
├── Direct 默认不进入复杂算法链
├── Smart 默认只选择一个模型
├── Multi-model 必须显式或条件激活
├── Probe 与回答调用分开
├── Runtime 更新必须原子化
└── Event 必须携带 Runtime Revision
```
