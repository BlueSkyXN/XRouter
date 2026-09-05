# 11｜从 main@61db4db 到 xrouter/v1 的迁移路线

- 文档状态：Implementation Roadmap
- 当前基线：`main@61db4db`
- 目标版本：`xrouter/v1`

## 1. 迁移原则

```text
不是整仓重写后一次替换
而是：
修正当前错误
→ 建立 Contract
→ 抽出 Core 基础层
→ 建立纯 Planner
→ 建立 Scheduler
→ 迁移算法
→ 增加 Panel
→ 删除 Legacy
```

当前尚未正式发布，因此：

- 可以破坏性修改配置；
- 不需要长期维护旧 Runtime；
- 但必须保留当前行为基线和 Golden Case，防止原始目标在重构中丢失。

## 2. 阶段总览

```text
M0  冻结目标与当前事实
M1  修复当前确定错误
M2  Runtime Contract 与配置编译器
M3  Protocol / Provider / Direct Fast Path
M4  Pure Planner 与 Smart Router
M5  Resource Model 与 Scheduler
M6  Sticky / Affinity / Guards / Race
M7  核心 MoV Flow 迁移
M8  高级 MoV Flow 补齐
M9  Events / Admin API / CLI
M10 Panel MVP
M11 切换主入口并删除 Legacy
M12 发布准备
```

## 3. M0｜冻结目标与当前事实

### 3.1 工作

```text
├── 将本组文档加入 docs/v1-design/
├── 固定 baseline commit=61db4db
├── 建立 tests/golden/current/
├── 记录当前 Route 解析和示例结果
├── 记录当前 Flow 的真实行为
└── 建立 Current → Target Traceability Matrix
```

### 3.2 产物

```text
docs/v1-design/*
tests/golden/current/*
```

### 3.3 退出条件

- 团队对产品北极星、目标组件和十类 Flow 保留达成一致；
- 当前功能与目标功能不再混写；
- 每个核心原始目标都有追溯行。

## 4. M1｜修复当前确定错误

仍在当前根 `package main` 中完成，避免把 Bug 搬进新架构。

### 4.1 修复项

```text
P0
├── dry-run 不得调用 Router Judge
├── judge_enabled 能够真实启用/关闭
├── shadow_evaluation 每个 Target 只调用一次
└── Responses input message array 正确提取正文和图像

P1
├── 明确或移除无效 prefix_cache.weight
├── Critic 失败不再静默继续
├── allow_partial 迁向 minimum_successes
└── 按 Flow 增加基础配置校验
```

### 4.2 新增测试

```text
TestDryRunNeverCallsJudge
TestJudgeOverrideCanEnableAndDisable
TestShadowCallsEachTargetExactlyOnce
TestResponsesMessageArrayAffectsRouting
TestCriticFailurePolicy
TestMoVShapeValidation
```

### 4.3 退出条件

- 当前 CI 全部通过；
- 新 P0 回归测试通过；
- 当前行为基线稳定。

## 5. M2｜Runtime Contract 与配置编译器

### 5.1 新增目录

```text
internal/contract/
├── manifest/
├── events/
└── adminapi/

internal/core/config/
internal/core/catalog/
schema/
config/
```

### 5.2 工作

```text
├── Runtime Manifest v1
├── YAML/JSON Strict Decode
├── Provider / Model / Target / Pool / Route 类型
├── Policy / Flow 类型
├── Normalize
├── Validate
├── Reference Resolve
├── Cycle / Conflict Detection
├── Route Index Compile
├── Flow Static Bounds
├── Runtime Revision Hash
└── Immutable Snapshot
```

### 5.3 兼容策略

新配置成为唯一正式格式。

提供一次性：

```bash
xrouter config migrate \
  --from config.example.json \
  --to config/xrouter.yaml
```

运行时不长期维护旧 JSON RouteConfig 语义。

### 5.4 退出条件

```text
xrouter validate -c config/example.yaml
```

可以完成：

- 未知字段拒绝；
- 所有引用解析；
- Flow 上界计算；
- Snapshot 构建；
- Revision 输出。

## 6. M3｜Protocol、Provider 与 Direct Fast Path

### 6.1 当前文件来源

```text
server.go
provider.go
responses.go
util.go
```

### 6.2 目标目录

```text
internal/core/protocol/openai/
internal/core/provider/
internal/core/server/
internal/core/deployment/
```

### 6.3 实现顺序

```text
1. Canonical Request
2. Provider Kind / Adapter Registry
3. Shared Transport per Provider
4. Direct Chat
5. Direct Responses Native
6. Direct Responses Shim
7. Direct Fallback
8. Streaming First-event Commit
```

### 6.4 不变量

```text
├── Direct 不改 Prompt
├── Provider Secret 不进入 Body
├── Stateful Responses 只走 Native
├── Shim 明确 Loss Boundary
├── 首事件前可 Fallback
└── Direct 不进入 Smart / MoV
```

### 6.5 退出条件

现有 Direct、Responses 和 Streaming 兼容测试全部迁到新包并通过。

## 7. M4｜Pure Planner 与 Smart Router

### 7.1 当前文件来源

```text
router.go
auto.go
judge.go
controls.go
prefix_cache.go 的只读部分
```

### 7.2 目标目录

```text
internal/core/routing/
internal/core/probe/
internal/core/plan/
```

### 7.3 工作

```text
├── Route Resolver
├── Request Feature Extractor
├── Hard Eligibility
├── Model Routing Score
├── Deployment Score Skeleton
├── Rule Evidence
├── Semantic Probe Plan
├── Router Judge Plan
├── Fallback Diversification
├── Multi-model Activation
├── Typed Plan Compiler
└── Explain Output
```

### 7.4 CLI

```bash
xrouter plan -c config/example.yaml -r request.json
```

必须零外部调用。

### 7.5 退出条件

```text
├── 同一 Snapshot + Request 得到确定 Plan
├── Responses 嵌套输入参与特征
├── Score Components 可解释
├── Hard Filter 不被任何 Adjustment 绕过
├── Fallback 可跨 Failure Domain
└── Golden Plan Tests 通过
```

## 8. M5｜资源模型与 Scheduler

### 8.1 新增目录

```text
internal/core/scheduler/
internal/core/deployment/
internal/core/state/
internal/core/executor/
```

### 8.2 工作

```text
├── Request Admission Queue
├── Global Call Limiter
├── Provider Limiter
├── Target Limiter
├── Per-request Budget
├── Cost Reservation
├── Deadline Propagation
├── Intermediate Memory Budget
├── Work Classes
├── Plan Variant Selection
├── Health Store
├── Breaker Store
└── Load Store
```

### 8.3 首批 Executor Node

```text
Invoke
Select
Verify
Gate
Fallback
Emit
```

### 8.4 退出条件

- 所有外部调用经过 Acquire / Release；
- 调用数、并发、Deadline 和内存上限有测试；
- Client Cancel 释放资源；
- Background 不影响 Essential。

## 9. M6｜Sticky、Affinity、Guards 与 Race

### 9.1 当前文件来源

```text
sticky.go
prefix_cache.go
race.go
metrics.go 的健康部分
```

### 9.2 工作

```text
├── Sticky Store
├── Canonical Prefix Builder
├── Weak / Strong Cache Evidence
├── Endpoint Fingerprint
├── Affinity Scoring
├── Guard Registry
├── Acceptance
├── Race Selector
├── Parallel Race
├── Hedged Race
└── Serial Escalation
```

### 9.3 退出条件

```text
├── 普通成功不形成无界强缓存亲和
├── Affinity 不绕过健康和容量
├── Acceptance 与 Selection 分开
├── Race Winner 取消 Losers
├── Reasoning Boundary 作为版本化 Guard
└── Hedged Race 有确定时序测试
```

## 10. M7｜迁移核心 MoV Flow

优先迁移当前实现较接近目标的 Flow：

```text
parallel_synthesize_v1
verify_then_escalate_v1
cascade_budget_v1
parallel_judge_select_v1
shadow_evaluation_v1
```

### 10.1 工作方式

每个 Flow：

```text
Config Validation
→ Flow Compiler
→ Plan Template
→ Static Bounds
→ Common Executor
```

Flow 本身不发 HTTP，不创建 goroutine。

### 10.2 退出条件

- `minimum_successes` 生效；
- Shadow 使用 Background Lane；
- Answer Judge 匿名候选；
- Verify 支持 abstain；
- 每个 Flow 有 Golden Plan 和 Execution Test。

## 11. M8｜补齐高级 MoV Flow

```text
best_of_n_self_consistency_v1
propose_critique_revise_v1
serial_chain_relay_v1
map_reduce_specialists_v1
dual_path_tool_acting_v1
```

### 11.1 特别要求

#### Best-of-N

必须实现 Adaptive N、Normalizer 和 Consensus，不再简单复用 MoA。

#### Propose / Critique / Revise

必须支持结构化 Critic Issues 和明确失败策略。

#### Map-Reduce

必须实现：

```text
Planner
→ Bounded Expand
→ Specialist Policies
→ Reducer
```

不能再映射到 Parallel Synthesize。

#### Dual Path

必须固定唯一 Tool-call Owner；Core 不执行实际工具。

## 12. M9｜Events、Admin API 与 CLI

### 12.1 Event

```text
DecisionEvent
PlanEvent
AttemptEvent
EvaluationEvent
```

### 12.2 Admin API

```text
validate
plan
preview
runtime apply
runtime status
rollback
events
provider status
```

### 12.3 CLI

```text
serve
validate
plan
preview
runtime
config
samples
doctor
version
```

### 12.4 退出条件

Panel 尚未开发时，CLI 已能完成全部必要 Core 管理。

## 13. M10｜Panel MVP

### 13.1 新增

```text
cmd/xrouter-panel/
internal/controlplane/
web/panel/
```

### 13.2 页面顺序

```text
1. Runtime 状态
2. Provider / Model / Target / Pool
3. Route / Policy / Flow
4. Samples / Prompts
5. Validate / Plan / Preview
6. Publish / Rollback
7. Decision / Attempt
```

### 13.3 存储

SQLite。

### 13.4 退出条件

- Panel 不实现算法副本；
- Panel 停止不影响 Core；
- Runtime Publish 使用完整 Manifest；
- Core 再次校验后原子切换。

## 14. M11｜切换主入口并删除 Legacy

### 14.1 删除或迁移完成

```text
根目录业务 *.go
旧 RouteConfig
旧 flow switch
旧 config.example.json 运行语义
旧 dry-run
旧 Metrics / Health 混合结构
```

### 14.2 保留

```text
CI
Release Packaging
Docker
Public API Compatibility Docs
Current Baseline Archive
```

### 14.3 双引擎期限

允许迁移期间短暂存在 Legacy 与 v1 Engine，但必须有明确删除阶段，不能长期维护两套算法。

## 15. M12｜发布准备

```text
├── 完整 README
├── Core-only Quick Start
├── Core + Panel Compose
├── Runtime Manifest Reference
├── OpenAI Compatibility Matrix
├── Flow Contracts
├── Scheduler Defaults
├── Security / Deployment Notes
├── Release Snapshot
└── v0.1.0-rc
```

## 16. 推荐 PR 批次

```text
PR 01  fix: correct current routing side effects
PR 02  docs: add v1 design and golden baseline
PR 03  feat: add runtime manifest and strict compiler
PR 04  refactor: extract protocol and provider adapters
PR 05  refactor: migrate direct fast path
PR 06  feat: add pure planner and plan CLI
PR 07  feat: add scheduler and runtime state stores
PR 08  refactor: migrate sticky, affinity and guards
PR 09  refactor: migrate race and core flows
PR 10  feat: complete advanced flow semantics
PR 11  feat: add events, admin API and management CLI
PR 12  feat: add panel MVP
PR 13  refactor: remove legacy engine
PR 14  release: prepare v0.1.0
```

## 17. 每阶段共同验收

```text
├── gofmt
├── go vet
├── unit tests
├── race tests
├── docs / examples contract
├── non-live smoke
├── release snapshot
└── Docker build
```

## 18. 风险控制

### 18.1 最大风险：边迁移边重新定义产品

处理：以 `00_PRODUCT_NORTH_STAR` 和 `02_TRACEABILITY_MATRIX` 为评审依据。

### 18.2 最大风险：新目录存在，但旧耦合原样搬迁

处理：每个阶段要求新的不变量测试，不以文件移动作为完成标准。

### 18.3 最大风险：Panel 过早固化不稳定 Schema

处理：Panel 必须在 Runtime Manifest、Admin API 和 Event Schema 稳定后开始。

### 18.4 最大风险：同时重写所有 Flow

处理：先完成 Scheduler 和公共 Plan Node，再分两批迁移。

## 19. 最终完成定义

```text
迁移完成
≠ 所有文件已经移动

迁移完成
= 原始能力可追溯
+ 算法有标准
+ Plan 有上界
+ Scheduler 统一执行
+ Contract 已版本化
+ Golden Case 可回归
+ Legacy 已删除
```
