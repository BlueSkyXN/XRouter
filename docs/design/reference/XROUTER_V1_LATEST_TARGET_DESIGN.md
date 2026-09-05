# XRouter v1 最新开发方向与目标设计

> 文档版本：`2026-09-03.r1`  
> 文档状态：**Latest Recommended Baseline / 后续开发默认基线**  
> XRouter 当前代码基线：`main@61db4db6052b78c3a3c44a7d70d700e9947ead0e`  
> 目标版本：`xrouter/v1`  
> 适用范围：产品方向、总体架构、领域边界、迁移顺序和阶段验收  
> 不替代：模块级 LLD、正式 JSON Schema、OpenAPI、具体任务卡和发布验收记录

---

## 0. 如何使用本文

本文综合以下三类证据，作为 XRouter 后续开发的最新推荐基线：

1. 当前 XRouter `main@61db4db` 的真实源码、配置、测试和构建形态。
2. `local/xrouter-v1-docset/` 中已有的产品北极星、目标架构、算法、Flow、Scheduler、Runtime Contract、测试和迁移设计。
3. Codex 任务 `01a06597-44a8-7dc1-a899-9645b90b20b5` 对 `1Panel AI Gateway v1.0.0` 的只读研究结论，以及由此形成的 XRouter 改进参考。

证据边界：

- XRouter 当前事实已在本地重新核对，当前 `HEAD` 仍为 `61db4db`。
- `1Panel AI Gateway` 事实来自 2026-09-03 的既有只读研究；本文不把其闭源二进制推断写成源码级事实，也不声称本轮重新验证了远端运行状态。
- 外部产品只作为设计参照，不构成 XRouter 的兼容承诺或复制目标。

优先级规则：

```text
本文件
└── 决定最新版产品方向、核心边界和迁移优先级

local/xrouter-v1-docset/docs/v1-design/*
└── 提供算法、Flow、Scheduler、Contract 和测试的详细规范

当前仓库 README / docs / code
└── 描述 main@61db4db 的已实现行为
```

若本文与旧 docset 在以下方面冲突，以本文为准：

- `Provider` 与 `UpstreamAccount` 的领域边界；
- Runtime Event 类型和 Usage 归属；
- Panel、持久化和原生 Southbound Adapter 的实施时序；
- 最新迁移波次与首批交付切片。

本文标记为“推荐基线”，含义是：**除非后续通过新 ADR 明确变更，设计和开发默认按本文推进；但它不虚构已经获得的发布批准、实现完成度或测试结果。**

---

## 1. 最终决策摘要

### 1.1 产品定位

XRouter v1 选择以下方向：

> **XRouter 是一个自托管、OpenAI-compatible、以 `model ID` 为策略入口的算法型模型路由与多模型调度运行时，并提供可选的运维控制面。**

在三个候选方向中，正式选择中间路径：

| 方向 | 决策 | 原因 |
|---|---|---|
| 纯路由引擎 | 不作为最终产品边界 | 缺少账号调度、运行证据、动态配置和可运营闭环 |
| **路由运行时 + 运维控制面** | **采用** | 保留算法差异化，同时补齐 Account、Admission、Telemetry、Revision 和管理入口 |
| 多租户企业 AI Gateway | v1 不采用 | 用户组织、计费、内容合规和复杂 RBAC 会显著扩大产品与安全责任 |

XRouter 不做 OpenRouter 替代品，也不复制 1Panel AI Gateway。两者提供的启示不同：

```text
XRouter 必须保留
├── model ID 即策略入口
├── Direct 信任基线
├── Smart Router
├── Prefix Cache Affinity
├── MoV / MoA
├── Race / Guard
├── 可解释、可预算的 Typed Plan
└── 源码、构建和运行边界可审计

XRouter 应吸收
├── Provider / Account 分层
├── 请求准入和账号并发
├── Request / Attempt 分层证据
├── Usage 与延迟口径
├── Runtime Revision / Snapshot
└── 可选而非强耦合的控制面
```

### 1.2 最终产品组成

```text
XRouter
├── XRouter Core           必需，可独立运行
├── xrouter CLI            必需，随 Core 发布
├── XRouter Panel          可选部署，后期交付
├── Runtime Contracts      Core、CLI、Panel 和自动化的共同协议
└── Typed Extensions       静态、受限、可验证的扩展点
```

部署制品保持两个：

```text
xrouter
└── Core 服务 + CLI 子命令

xrouter-panel
└── Control Plane API + Web UI + SQLite
```

“Panel 可选”表示部署时可不运行 Panel，不表示 Panel 可以复制 Core 算法，也不表示 Core 可以依赖 Panel 才启动。

### 1.3 v1 必须完成的五个基础能力

1. **Runtime Contract 与 Immutable Snapshot**：完整配置严格编译、版本化、原子切换、可回滚。
2. **Pure Planner 与 Typed Execution Plan**：规划与真实调用分离，所有 Flow 有静态上界。
3. **Admission + Scheduler**：客户端请求、每次上游调用、账号、Target 和 Background 工作统一准入。
4. **Provider / Account / Model / Target 分层**：模型能力选择和具体账号部署选择分开。
5. **Request / Decision / Plan / Attempt / Evaluation Evidence**：每次真实调用可追踪，但默认不保存正文。

---

## 2. 当前事实与目标差距

### 2.1 当前事实

`main@61db4db` 当前仍是：

```text
一个 Go module
一个根 package main
一个 xrouter binary
一个 Docker image
一个 JSON config
单进程内存状态
无正式 Admin API
无完整 CLI 子命令树
无 Panel
无统一服务级 Scheduler
```

当前已经存在、需要保留并迁移的能力：

- `/v1/chat/completions`、`/v1/responses`、`/v1/models`；
- Direct Alias、Smart Router、Router Judge；
- Prefix Cache bookkeeping、Sticky、运行健康调整；
- MoA、十类公开 MoV 名称、Race、Boundary Guard；
- Shadow / Listener；
- 显式 unknown model policy；
- 非 root Docker、静态 Go binary、CI / smoke / package 基础。

### 2.2 当前确定问题

进入结构迁移前必须先处理：

| ID | 问题 | 当前证据结论 |
|---|---|---|
| BUG-001 | `dry_run` 可能调用 Router Judge | 已从调用顺序确认 |
| BUG-002 | `judge_enabled` 只能关闭，不能从关闭状态真正启用 | 已从条件分支确认 |
| BUG-003 | `shadow_evaluation_v1` 可能重复触发 Shadow | 已从 Flow 与通用后处理确认 |
| BUG-004 | Responses `input[].content[]` 正文未被通用特征提取完整读取 | 已确认正文问题；图像问题需要单独失败用例证明 |
| BUG-005 | `prefix_cache.weight` 与 Smart Weight 语义重复 | 需在配置迁移前收口 |
| BUG-006 | Flow 只有通用校验，`allow_partial`、Critic 失败等语义不完整 | 需建立 Flow 级回归基线 |

不得把这些问题原样搬入新模块。

### 2.3 当前迁移位置

严格按照旧 docset 的 M0–M12 退出标准：

- `local/xrouter-v1-docset/` 已存在且校验和完整；
- 但它位于被忽略的 `local/`，尚未成为仓库文档基线；
- `tests/golden/current/` 尚不存在；
- M1 的已知问题尚未修复；
- M2 之后的目标目录和 Runtime Contract 尚未实现。

因此当前属于：

```text
迁移前基线
└── M0 材料已准备，但 M0 尚未退出，M1 尚未开始
```

---

## 3. 架构决策

下列决策作为本文的稳定约束。变更时必须新建 ADR，并说明对 Manifest、Event、Golden、迁移和兼容性的影响。

| Decision ID | 决策 | 状态 |
|---|---|---|
| DEC-001 | 产品采用 Core + CLI + 可选 Panel | Recommended Baseline |
| DEC-002 | 首版只有 `xrouter` 和 `xrouter-panel` 两个部署制品 | Recommended Baseline |
| DEC-003 | Core 不强依赖数据库，Panel 首版可使用 SQLite | Recommended Baseline |
| DEC-004 | `Provider` 与 `UpstreamAccount` 分离 | Recommended Baseline |
| DEC-005 | Model Routing 与 Deployment Routing 分成两阶段 | Recommended Baseline |
| DEC-006 | `plan`、`preview`、`execute` 三种运行模式严格分离 | Recommended Baseline |
| DEC-007 | 所有真实外部调用必须经过统一 Scheduler | Recommended Baseline |
| DEC-008 | 公开保留具名 Flow，内部编译 Typed Plan，不开放任意 DAG | Recommended Baseline |
| DEC-009 | Runtime Manifest 严格编译为不可变 Snapshot，并原子发布 | Recommended Baseline |
| DEC-010 | Northbound v1 保持 OpenAI-compatible；Southbound 使用 Adapter 边界 | Recommended Baseline |
| DEC-011 | Runtime Event 默认只记录 metadata，不保存 Prompt/Response 正文 | Recommended Baseline |
| DEC-012 | 首版只提供静态 Typed Extensions，不建设动态插件市场 | Recommended Baseline |
| DEC-013 | Panel 在 Contract、Planner、Scheduler 稳定后开发 | Recommended Baseline |
| DEC-014 | v1 不建设多租户组织、计费、内容合规、SSO/LDAP | Recommended Baseline |

---

## 4. 系统上下文与部署边界

### 4.1 系统上下文

```mermaid
flowchart LR
    Client[OpenAI-compatible Client] --> Core[XRouter Core]
    CLI[xrouter CLI] --> Core
    Panel[XRouter Panel] --> Core
    Automation[Automation / GitOps] --> Core

    Core --> OAI[OpenAI-compatible Upstream]
    Core --> ANT[Optional Native Anthropic Adapter]
    Core --> GEM[Optional Native Gemini Adapter]

    Core --> Metrics[Prometheus]
    Core --> Logs[Structured Log / JSONL]
    Core -. optional .-> OTLP[OTLP]
    Core -. optional .-> PanelEvents[Panel Event Ingest]

    Panel --> SQLite[(Panel SQLite)]
```

### 4.2 数据面与控制面

```text
Data Plane
└── Core 直接接收 /v1 请求并调用 Provider

Control Plane
├── Runtime Manifest
├── Admin API
├── Runtime Revision
├── CLI
├── Panel
└── 自动化发布工具
```

禁止的数据链路：

```text
Client → Panel → Core → Provider
```

正确的数据链路：

```text
Client → Core → Provider
```

Panel 停止、升级或数据库不可用不得中断已经生效的 Core `/v1` 流量。

### 4.3 目标部署形态

#### Core-only

```text
Client → xrouter Core → Upstream
             │
             ├── Runtime Manifest file
             ├── xrouter CLI
             └── Metrics / JSONL / OTLP
```

#### Core + Panel

```text
Browser → xrouter-panel → Runtime Manifest → xrouter Core → Upstream
                           ▲                    │
                           └──── Events ────────┘
```

#### v1 不要求

- 多 Core 分布式一致性控制面；
- Redis、Kafka、ClickHouse；
- Kubernetes Operator；
- 独立 Worker；
- 独立 Lab；
- 跨区域 Runtime 自动分发。

---

## 5. 目标总体架构

```mermaid
flowchart TD
    subgraph CP[Optional Control Plane]
        UI[CLI / Panel / Automation]
        STORE[(Drafts / Revisions / Samples / Prompts)]
        VALIDATE[Schema + Graph Validation]
        COMPILE[Runtime Compiler]
        UI --> STORE --> VALIDATE --> COMPILE
    end

    MANIFEST[Versioned Runtime Manifest] --> COMPILE
    COMPILE -->|atomic publish| SNAP[Immutable Runtime Snapshot]

    subgraph CORE[XRouter Core]
        PUBLIC[OpenAI-compatible Public API]
        IDENTITY[Auth + Access Profile]
        ADMISSION[Request Admission]
        ADAPTER_IN[Protocol Adapter / Canonical Request]
        RESOLVER[Route Resolver]
        ANALYZE[Request Analyzer]
        PROBES[Optional Semantic / Judge Probes]
        POLICY[Policy Finalize]
        PLAN[Typed Execution Plan]
        SCHED[Budget-aware Scheduler]
        EXEC[Plan Executor]
        DEPLOY[Deployment Scheduler]
        ADAPTER_OUT[Provider Adapter]

        PUBLIC --> IDENTITY --> ADMISSION --> ADAPTER_IN --> RESOLVER
        RESOLVER --> ANALYZE --> PROBES --> POLICY --> PLAN
        PLAN --> SCHED --> EXEC --> DEPLOY --> ADAPTER_OUT

        SNAP --> IDENTITY
        SNAP --> RESOLVER
        SNAP --> POLICY
        SNAP --> SCHED
        SNAP --> DEPLOY
        SNAP --> ADAPTER_OUT
    end

    ADAPTER_OUT --> UPSTREAM[Upstream Providers]

    PUBLIC --> EVENTS[Runtime Evidence]
    RESOLVER --> EVENTS
    PLAN --> EVENTS
    SCHED --> EVENTS
    EXEC --> EVENTS
    DEPLOY --> EVENTS
    ADAPTER_OUT --> EVENTS

    EVENTS --> SINKS[Metrics / Log / JSONL / OTLP / Panel]
```

主链固定为：

```text
model ID
→ Route
→ Canonical Request + Features
→ Hard Eligibility
→ Optional Probe
→ Policy Finalize
→ Typed Execution Plan
→ Scheduler
→ Deployment Selection
→ Provider Adapter
→ Runtime Evidence
```

---

## 6. 组件与所有权

| 组件 | 拥有的数据/语义 | 不允许承担 |
|---|---|---|
| Core Public API | OpenAI-compatible 请求和响应边界 | Panel 页面、Draft 编辑、用户组织管理 |
| Algorithm Kernel | Route、Features、Evidence、Decision、Plan | HTTP 上游调用、goroutine、动态状态更新 |
| Execution Runtime | Admission、Scheduler、Executor、Provider 调用、动态状态 | 复制一套规划算法 |
| CLI | 本地和远程管理入口 | 自行实现简化版 Planner |
| Panel | Draft、Revision、Sample、Prompt、运行查看 | `/v1` 数据面、路由算法副本 |
| Runtime Contract | Manifest、Admin API、Event Schema | Core 私有可变对象 |
| Typed Extensions | 静态 Adapter、Probe、Guard、Sink、Flow Compiler | 任意脚本、任意 DAG、绕过 Scheduler |

### 6.1 Algorithm Kernel

```text
Algorithm Kernel
├── Config Compiler
├── Runtime Catalog
├── Route Resolver
├── Request Analyzer
├── Eligibility
├── Rule Evidence
├── Semantic Probe Planner
├── Router Judge Planner
├── Model Router
├── Fallback Planner
├── Multi-model Activation
├── Flow Compiler
└── Typed Plan Compiler
```

Kernel 必须是确定性、可测试的纯规划层。它不得：

- 调用上游 HTTP；
- 启动后台 goroutine；
- 更新 Sticky、Affinity、Health、Breaker 或 Load；
- 执行 Shadow；
- 写 Event Sink；
- 读取 Panel SQLite。

### 6.2 Execution Runtime

```text
Execution Runtime
├── Public API
├── Admin API
├── Request Admission
├── Upstream Scheduler
├── Plan Executor
├── Deployment Scheduler
├── Provider Adapter
├── Streaming
├── Runtime State
└── Event Output
```

### 6.3 CLI

目标命令：

```text
xrouter
├── serve
├── validate
├── plan
├── preview
├── doctor
├── version
├── config migrate|format|diff
├── runtime status|apply|rollback|export
└── samples build|import|export
```

CLI 边界正式收口为：

```text
Local Mode
└── 通过 Contract DTO 调用同一 Kernel application service；
    不依赖在线 Runtime 的可变内部结构。

Remote Mode
└── 只调用 Core Admin API。
```

### 6.4 Panel

Panel MVP 只做算法控制面：

- Core 状态、Active Revision、Provider/Account/Target 健康；
- Provider、Account、Model、Target、Pool；
- Route、Policy、Flow、Guard；
- Sample、Rule、Router Judge / Verifier / Reducer Prompt；
- Validate、Plan、Preview、Publish、Rollback；
- Request、Decision、Plan、Attempt、Evaluation 查看。

Panel 不负责：

- 承接用户模型流量；
- 重写或复制路由算法；
- 在数据库中保存 Core 热路径的可变对象；
- 组织、部门、席位、SSO、LDAP；
- 多租户计费；
- 默认保存 Prompt、Tool Argument 或 Response 正文。

Panel 的 Control Plane API 与 Core Admin API 是两个边界：

```text
Panel Control Plane API
└── 面向 Web UI，管理 Draft、Revision、Sample、Prompt、Job 和查询视图

Core Admin API
└── 面向 CLI、Panel 和自动化，执行 validate、plan、preview、apply、status、rollback
```

Panel 必须把完整 Manifest 交给 Core Admin API；不得通过私有数据库连接、共享内存或零散字段 Patch 修改 Core。

### 6.5 目标目录与依赖方向

```text
cmd/
├── xrouter/
└── xrouter-panel/

internal/
├── contract/
│   ├── manifest/
│   ├── adminapi/
│   └── events/
├── core/
│   ├── config/
│   ├── catalog/
│   ├── identity/
│   ├── admission/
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
├── controlplane/
│   ├── api/
│   ├── store/
│   ├── revisions/
│   ├── samples/
│   ├── prompts/
│   ├── jobs/
│   └── events/
└── cli/

extensions/builtin/
web/panel/
schema/
config/
algorithms/
examples/
tests/
```

依赖方向：

```text
contract
↑
core kernel ← core runtime ← cmd/xrouter
↑                 ↑
cli application ──┘

contract ← controlplane ← cmd/xrouter-panel
```

强制规则：

- `contract` 不依赖 `core` 或 `controlplane`；
- Kernel 不依赖 HTTP Server、Panel Store 或具体 Event Sink；
- `controlplane` 不导入 Core 私有规划实现，只调用 Admin API 或共享 Contract；
- Provider 特例只进入 `provider`/Adapter，不散落在 `routing` 和 Flow；
- Flow Compiler 只生成 Plan，不发 HTTP、不创建 goroutine；
- `cmd/*` 只负责装配和进程生命周期，不承载领域算法。

---

## 7. 最新领域模型

### 7.1 六层资源模型

旧 docset 将“具体账号、Base URL、凭据、协议和容量”全部称为 `Provider`。结合外部网关研究后，最新版明确拆成：

```text
Provider
└── 上游厂商/协议族及 Adapter 能力，例如 openai、anthropic、gemini

UpstreamAccount
└── 一个具体账号或 Endpoint：CredentialRef、BaseURL、Priority、Capacity、Health

Model
└── 与账号无关的逻辑模型能力和任务质量画像

Target
└── Model 在某个 Account 上的可执行绑定：upstream_model、protocol、pricing override

Pool
└── Model Pool 或 Deployment/Target Pool

Route
└── 客户端可见 model ID 对应的策略入口
```

关系：

```text
Client model ID
→ Route
→ Strategy / Policy / Flow
→ Model or Model Pool
→ Target or Deployment Pool
→ UpstreamAccount
→ Provider Adapter
```

### 7.2 对象定义

#### Provider

拥有：

- `id`、`kind`；
- 支持的 Southbound protocol；
- Adapter ID；
- 默认错误分类和能力声明；
- 不含任何具体 API Key。

#### UpstreamAccount

拥有：

- `provider_id`；
- `base_url`、`credential_ref`、静态 header；
- `priority`、`weight`、`max_inflight`、可选 RPM/TPM；
- `enabled`；
- `failure_domain`：provider/account/region/endpoint；
- Health、Cooldown、Breaker、Load 等动态状态的 key。

#### Model

拥有：

- family、context window、max output；
- chat/responses/tools/vision/json/reasoning 等能力；
- task-specific quality prior；
- uncertainty prior。

不得拥有：API Key、Endpoint、当前负载、账号健康。

#### Target

拥有：

- `model_id`；
- `account_id`；
- `upstream_model`；
- `protocol`；
- pricing；
- capability override；
- Target 级并发或 Failure Domain override。

Target 是 Deployment Scheduler 最终选择和 Provider Adapter 最终调用的执行单位。

#### AccessProfile

v1 只定义轻量调用方策略，不扩张为企业身份系统：

- 允许的 Route/Model 范围；
- 请求并发上限；
- 单请求预算上限；
- 请求优先级；
- 是否允许指定 Request Override。

当前静态 API Key 可在迁移期映射到默认 `AccessProfile`。v1 不要求用户、用户组、组织或席位模型。

### 7.3 配置迁移原则

当前配置：

```text
ProviderConfig + TargetConfig
```

迁移时按以下规则生成默认对象：

```text
每个旧 ProviderConfig
→ 一个 Provider kind
+ 一个默认 UpstreamAccount

每个旧 TargetConfig
→ 一个 Model profile
+ 一个绑定默认 Account 的 Target
```

自动迁移必须输出诊断，不能静默猜测：

- 相同 upstream model 是否合并为一个逻辑 Model；
- pricing/capability 差异属于 Model 还是 Target override；
- Provider ID 中隐含的账号、区域和 endpoint；
- 旧 fallback 顺序如何转换成 Pool/Policy。

---

## 8. Runtime Contract 与 Snapshot

### 8.1 三类稳定契约

```text
Runtime Manifest
└── 完整、版本化、可发布、可回滚的运行配置

Admin API
└── validate / plan / preview / apply / status / rollback / events

Event Schema
└── Request / Decision / Plan / Attempt / Evaluation 证据
```

Panel、CLI 和自动化只通过 Contract DTO 与 Core 协作，不直接操作 Core 在线对象。

### 8.2 Manifest 编译

```text
Runtime Manifest
→ Strict Decode
→ Normalize
→ Validate
→ Resolve References
→ Detect Cycle / Conflict
→ Compile Index / Plan Bounds
→ Compute Revision Digest
→ Immutable Runtime Snapshot
→ Atomic Swap
```

任何一步失败：

```text
active snapshot unchanged
```

每个请求在开始时只读取一次 Snapshot；同一请求执行期间不得切换 Revision。

### 8.3 Core 重启后的有效配置

为避免“Panel 掉线后 Core 可运行，但 Core 重启后找不到最后 Revision”的空白，v1 明确支持两种启动策略：

```text
File-managed Mode
└── 由挂载的 Runtime Manifest 启动；发布由外部原子替换文件并触发 apply。

Core-managed Revision Mode
└── Core 在配置的 state_dir 中原子保存已验证 Manifest；
    重启时只加载最后成功发布的 Revision。
```

约束：

- `state_dir` 是文件级 Runtime Revision 存储，不是请求热路径数据库；
- Manifest 与 secret 分离，只保存 `SecretRef`；
- 文件写入必须 `temp + fsync + rename`；
- 新 Revision 编译失败不能覆盖 last-known-good；
- Ephemeral Mode 可以存在，但必须显式配置，并明确重启后需要重新下发 Manifest。

### 8.4 Panel 存储

Panel 首版使用 SQLite 保存：

- Drafts；
- Runtime Revisions；
- Resource Catalog；
- Policies / Flows；
- Samples / Prompts；
- Internal Jobs；
- Recent Events。

SQLite 不进入 Core 请求热路径。Panel 数据库不可用时，Core 使用 last-known-good Snapshot 继续运行。

---

## 9. 请求模式与算法主链

### 9.1 三种模式

| 模式 | Semantic Probe | Router Judge | 回答模型 | 更新状态 | 目标 |
|---|---:|---:|---:|---:|---|
| `plan` | 否 | 否 | 否 | 否 | 确定性静态规划 |
| `preview` | 可选 | 可选 | 否 | 否 | 真实路由预览 |
| `execute` | 按策略 | 按策略 | 是 | 是 | 正常请求执行 |

`plan` 必须零外部调用。`preview` 中的 Probe 也是外部调用，必须经过 Scheduler，但不得改变 Health、Sticky 或 Affinity。

### 9.2 Direct Fast Path

```text
Public Model ID
→ Exact Direct Route
→ Target / Deployment Selection
→ Provider Adapter
→ Upstream
```

Direct 默认不进入：

- Request semantic classification；
- Router Judge；
- Multi-model Activation；
- Prompt rewrite；
- Hidden system prompt。

只允许：

- 固定 public model ID 到 Model/Target/Pool 的映射；
- 运行时健康与容量约束；
- 明确配置的 fallback；
- OpenAI contract 必需的协议适配。

### 9.3 Smart Router 两阶段决策

```text
阶段一：Model Routing
├── Task / Complexity / Risk
├── Hard Capabilities
├── Context / Max Output
├── Quality Prior
├── Cost / Latency Budget
└── Rule / Semantic / Judge Evidence

阶段二：Deployment Routing
├── Account Priority / Capacity
├── Target Availability
├── Health / Breaker / Cooldown
├── Failure Domain
├── Current Load
├── Session Affinity
└── Prefix Cache Affinity
```

动态账号负载不得污染 Model 的任务质量画像。

### 9.4 Semantic Probe 的位置

借鉴外部网关的样本分类能力，但只把它作为有界证据：

```text
Semantic Probe
├── task label
├── complexity label
├── risk label
├── top matches
├── confidence / margin
└── abstain
```

Semantic Probe 不得：

- 直接绕过 Hard Eligibility；
- 直接指定具体 Account；
- 默认触发多模型；
- 在 `plan` 中产生外部调用。

### 9.5 Router Judge 的位置

Router Judge 编译为显式 Probe Node，只在候选接近、任务价值或风险较高且预算允许时运行。它只能对已通过 Hard Eligibility 的候选做有界修正。

---

## 10. Typed Plan、Scheduler 与执行

### 10.1 具名 Flow 与 Typed Plan

公开 Flow ID 继续保留：

```text
parallel_synthesize_v1
parallel_judge_select_v1
best_of_n_self_consistency_v1
propose_critique_revise_v1
serial_chain_relay_v1
map_reduce_specialists_v1
verify_then_escalate_v1
cascade_budget_v1
dual_path_tool_acting_v1
shadow_evaluation_v1
```

内部统一编译为有限节点：

```text
Invoke / Select / FanOut / Expand / Judge / Verify
Gate / Reduce / Race / Fallback / Shadow / Emit
```

用户不能任意拼装 DAG。新增 Flow 必须提供：

- Config Schema；
- Flow Compiler；
- Static Bounds；
- Explain；
- Golden Plan；
- Execution Test。

### 10.2 两级准入

```text
Request Admission
├── Global request concurrency
├── AccessProfile concurrency
├── Route concurrency
├── Bounded queue
└── Queue timeout / typed rejection

Upstream Call Scheduler
├── Global call concurrency
├── Provider concurrency
├── Account concurrency
├── Target concurrency
├── Per-request max calls / parallel calls
├── Estimated cost
├── Deadline
├── Intermediate memory
└── Background capacity
```

### 10.3 工作优先级

```text
Essential
├── Primary
├── Acting Model
├── Required Reducer / Verifier
└── Required Fallback

Enhancement
├── Semantic Probe
├── Router Judge
├── Extra Reference / Critic
└── Hedge Attempt

Background
├── Shadow
└── Posthoc Evaluation
```

资源优先级：

```text
Essential > Enhancement > Background
```

Background 默认 `TryAcquire`，容量不足直接放弃并记录原因，不排队阻塞用户请求。

### 10.4 Plan Degradation

```text
Full Plan
→ Reduced Plan
→ Single Strong
→ Single Fast or Reject
```

降级必须选择预先验证的 Plan Variant，不能在运行时任意删节点。任何降级原因进入 `PlanEvent`。

### 10.5 Deployment Scheduler

```text
Eligible Targets
→ Eligible Accounts
→ Health / Cooldown / Breaker Filter
→ Highest Available Priority Tier
→ Weighted Power-of-Two
→ Affinity Adjustment
→ Lease Acquire
```

`429`、超时、连接错误、Provider 5xx、内容 Guard 失败必须使用不同的错误分类和 fallback policy。Fallback 优先跨账号、Endpoint、Provider、Region 或 Model Family 分散故障域。

---

## 11. Protocol Adapter 边界

### 11.1 Northbound

v1 的公开兼容边界继续是：

- `POST /v1/chat/completions`
- `POST /v1/responses`
- `GET /v1/models`
- `/healthz`
- `/metrics`
- 受保护的 debug/admin endpoint

XRouter 不承诺成为完整 OpenAI API clone。

### 11.2 Southbound

Adapter 负责：

- Canonical Request 到 Provider Request；
- 非流式响应转换；
- SSE event 转换和终止语义；
- Tools / Tool Result ID 映射；
- Reasoning / Thinking 可见边界；
- Usage / Cached / Reasoning Token 归一化；
- Provider Error 分类；
- Capability 声明。

实施顺序：

1. 先把当前 OpenAI-compatible provider 路径抽成 Adapter。
2. 建立 Chat / Responses / Streaming / Tools / Error Golden Fixtures。
3. 再按真实需求增加 Native Anthropic Messages。
4. 再按真实需求增加 Gemini GenerateContent。
5. Images、Embeddings 不因外部产品支持而自动进入 v1 范围。

Stateful Responses 不能静默降级为 Chat Shim；Loss Boundary 必须显式。

---

## 12. Runtime Evidence 与可观测性

### 12.1 最新 Event 模型

吸收外部研究中的 Request/Attempt 分层，同时保留 XRouter 算法运行时需要的 Plan/Evaluation：

```text
RequestEvent
└── 一次 Northbound 请求的开始/完成、最终状态、总时延和聚合 Usage

DecisionEvent
└── 为什么匹配 Route、通过/淘汰哪些候选、为何选择 Model/Flow

PlanEvent
└── Typed Plan、Variant、静态上界、预算和降级原因

AttemptEvent
└── 每一次 Probe/Model/Reference/Judge/Verifier/Reducer/Shadow 上游调用

EvaluationEvent
└── Shadow、Judge Select、Verifier、Guard 或离线评测结果
```

v1 **不单独增加 `UsageEvent`**。Usage 采用两层归属：

- 每个 `AttemptEvent` 记录该次上游调用的 normalized usage；
- `RequestEvent.completed` 记录整次请求的聚合 usage 与 cost。

这样保留 Request/Attempt/Usage 分层语义，同时避免重复事件和流式结束时的幂等问题。若未来需要独立计费账本，再通过新 Contract 版本增加 Usage Ledger。

### 12.2 关联 ID

所有事件至少包含：

```text
schema
event_id
event_type
timestamp
request_id
runtime_revision
access_profile_id
```

按类型增加：

- `plan_id`；
- `node_id`；
- `attempt_id` / `attempt_index`；
- `model_id`、`target_id`、`account_id`、`provider_id`；
- `flow_id`、`work_class`。

### 12.3 时间边界

统一记录：

```text
request_total_ms
queue_wait_ms
upstream_connect_ms   # 能可靠获得时
ttfb_ms               # 首个响应字节/事件
upstream_duration_ms
stream_duration_ms
```

不得把总耗时、排队耗时和上游耗时混成一个 latency。

### 12.4 Usage 与成本

标准字段：

- input tokens；
- output tokens；
- cached input tokens；
- reasoning tokens；
- total tokens；
- `usage_source`：`upstream` / `reconstructed` / `unknown`；
- estimated cost；
- reported cost（Provider 可提供时）。

### 12.5 隐私边界

默认禁止 Event 保存：

- Prompt、Messages；
- Tool Arguments / Tool Results；
- 完整 Response；
- Provider credential；
- 原始 Semantic Sample 正文。

允许默认记录：

- 不可逆 hash；
- token 数；
- 长度和结构特征；
- route/model/target/account ID；
- typed error；
- 显式 reason code。

正文审计属于单独产品域，v1 不建设。

### 12.6 Event Sink

首版支持：

- no-op；
- structured log；
- JSONL；
- Prometheus aggregate；
- 可选 OTLP；
- 可选 HTTP to Panel。

Event Sink 不得阻塞主响应。必须使用有界缓冲，缓冲满时按优先级丢弃，并暴露 dropped event 指标。

---

## 13. 安全与信任边界

### 13.1 Public API 与 Admin API

- `/v1` 与 `/admin/v1` 使用独立权限；
- Admin API 优先独立监听地址，默认 loopback；
- `/healthz` 可公开，其余 debug、metrics、admin 按配置鉴权；
- Panel 不持有可绕过 Core 校验直接修改在线对象的能力。

### 13.2 Secret

- Runtime Manifest 只保存 `SecretRef`；
- 不把完整 Key 写入 Event、日志、Snapshot digest 输入或 Panel 导出；
- 迁移期保留现有 env/inline 能力时，必须明确弃用计划；
- 未来 API Key 生命周期只保存 hash、prefix 和 mask，明文只在创建时返回一次。

### 13.3 容器与文件系统

继续保持当前优势：

- non-root；
- 静态 binary；
- `-trimpath` 和版本注入；
- OCI source/version/revision labels；
- 可兼容 read-only rootfs；
- 只给 Runtime Revision 和 Panel data 配置显式可写目录。

### 13.4 Request Override

Override 必须由 Route 和 AccessProfile 双重允许，只能修改白名单字段。Provider API Key override 仍是敏感路径，Header 与 Body 输入必须统一验证，不得扩散到其他 Target/Account。

---

## 14. NFR 驱动的架构约束

| NFR | 架构决策 | 验证方向 |
|---|---|---|
| 确定性 | 同 Snapshot + 同请求 + 同状态视图得到同一 Plan | Golden Plan / fixed clock / seeded selector |
| 有界资源 | 每个 Flow 有 max calls、parallel、bytes、cost | Static bounds + Scheduler tests |
| 可用性 | Panel/SQLite/Event Sink 故障不阻断 Core | Failure injection / last-known-good |
| 一致性 | Runtime 完整编译并原子切换 | invalid apply leaves active unchanged |
| 性能 | Direct Fast Path 不进入无关 Probe/Flow | benchmark + call graph tests |
| 并发安全 | 所有调用持 Lease，所有退出路径 Release | race tests + cancellation tests |
| 可观测性 | Request 可追踪到所有 Plan Node 和 Attempt | correlation tests |
| 隐私 | 默认无正文、无 secret | event redaction tests |
| 兼容性 | Chat/Responses/Streaming/Tools 有 Loss Matrix | protocol golden fixtures |
| 可运维性 | 配置可 validate/plan/preview/apply/rollback | Admin API / CLI contract tests |
| 可发布性 | Core-only 与 Core+Panel 独立制品 | package / smoke / Docker tests |

数值型 SLO（例如吞吐、P95、队列上限、Event 丢弃阈值）不在 HLD 中臆定，进入 Scheduler/Performance SPEC 后根据目标部署规模确定。

---

## 15. v1 范围

### 15.1 必须交付

- Core + CLI；
- Runtime Manifest / Admin API / Event Schema；
- Provider / Account / Model / Target / Pool / Route；
- `plan` / `preview` / `execute`；
- Direct、Smart、现有具名 Flow；
- Typed Plan、Scheduler、Deployment Scheduler；
- Request/Decision/Plan/Attempt/Evaluation Evidence；
- Prefix/Sticky/Guard/Race 迁移；
- Core-only 启动、Revision apply/rollback；
- Golden、unit、race、protocol、smoke 和 package 验证。

### 15.2 Panel MVP 才交付

- Draft / Revision；
- Provider / Account / Model / Target / Pool 管理；
- Route / Policy / Flow / Prompt / Sample；
- Validate / Plan / Preview / Publish / Rollback；
- 近期 Event 和 Provider/Account 状态查看；
- SQLite 单机存储。

### 15.3 延后但保留扩展边界

- Native Anthropic / Gemini Adapter；
- OTLP；
- hashed API Key 生命周期；
- AccessProfile 更细粒度授权；
- 多 Core 分发；
- 外部 PostgreSQL Control Store。

### 15.4 v1 明确不做

- 用户组织、部门、席位；
- SSO / LDAP；
- 多租户计费；
- 内容合规、敏感词和正文审计；
- Prompt Marketplace；
- 任意 Agent 工具执行平台；
- 任意 DAG 工作流；
- 动态 Go Plugin、脚本或 Wasm 热加载；
- Plugin Marketplace；
- 独立 Lab、Worker、Operator；
- Redis/Kafka/ClickHouse 作为前置依赖。

---

## 16. 最新迁移路线

本路线取代旧文档中粒度不同的 M0–M12 排序，但继续复用其详细算法、Flow、Scheduler 和测试规范。

### W0｜冻结基线并修复确定错误

工作：

- 将 v1 设计基线纳入正式 `docs/v1-design/`；
- 建立 `tests/golden/current/`；
- 固定 `main@61db4db` 行为样本；
- 修复 BUG-001～BUG-006；
- 增加对应 focused regression tests。

退出条件：

- 当前行为与目标行为分开记录；
- P0 测试全部通过；
- 现有 Direct/Smart/Responses/MoV/Race 基线可重复。

### W1｜先建立可观测骨架，不改变路由结果

工作：

- 全链路 `request_id`；
- 定义 Event Envelope 和五类 Event；
- 定义 no-op/recording sink；
- 为 direct/fallback/judge/reference/reducer/race/shadow/listener 分配 Attempt；
- 记录 status、typed error、duration、usage source；
- 默认不改变候选排序和最终响应。

退出条件：

- 一次请求产生的所有真实上游调用可完整关联；
- Event instrumentation 不改变旧 Golden 路由结果；
- Sink 失败不影响响应。

### W2｜Runtime Manifest、六层资源模型与 Snapshot

工作：

- 正式 JSON Schema / OpenAPI / Event Schema；
- Provider / Account / Model / Target / Pool / Route；
- AccessProfile 最小模型；
- Strict Decode、Normalize、Validate、Resolve、Compile；
- Revision digest 和 immutable Snapshot；
- 旧 JSON 一次性迁移命令；
- last-known-good 文件级 Revision。

退出条件：

- 未知字段、悬空引用、循环、非法 Flow 和越界预算 fail closed；
- 同内容得到同 digest；
- 失败 apply 不改变 active Revision；
- Core 可从最后有效 Manifest 重启。

### W3｜Protocol / Provider Adapter / Direct Fast Path

工作：

- Canonical Request/Response；
- OpenAI-compatible Adapter；
- Provider kind registry；
- Account transport/credential boundary；
- Direct Chat、Responses Native/Shim、Streaming、Fallback；
- `xrouter serve`、`validate`。

退出条件：

- Direct 不改 Prompt；
- Stateful Responses 不错误降级；
- 首事件前可 fallback，首事件后不拼接第二错误对象；
- 现有 Direct/Responses/Streaming Golden 全部迁移。

### W4｜Pure Planner 与两阶段 Smart Router

工作：

- Route Resolver；
- Canonical Features；
- Hard Eligibility；
- Model Routing；
- Probe Planner；
- Deployment candidates；
- Fallback diversification；
- Multi-model Activation；
- Typed Plan Compiler；
- `xrouter plan` / `preview`。

退出条件：

- `plan` 零外部调用；
- score component 可解释；
- Hard Filter 不被 Rule/Probe/Judge 绕过；
- Responses 嵌套输入参与特征；
- Model 与 Account 动态状态不混用。

### W5｜Admission、Account Scheduler 与预算

工作：

- Request Admission；
- Global/Provider/Account/Target/Request limiter；
- bounded queue；
- Lease Acquire/Release；
- cost/deadline/memory/background budget；
- Health/Breaker/Cooldown/Load；
- Deployment Scheduler；
- Plan Variant selection。

退出条件：

- 所有外部调用经过 Scheduler；
- cancel、timeout、panic-safe 路径释放 Lease；
- Account 满载/冷却时无竞态切换；
- Background 不抢占 Essential；
- queue 和 attempt timing 可观测。

### W6｜Affinity、Guard、Race 与 Flow 迁移

顺序：

1. Sticky / Prefix Affinity；
2. Guard Registry；
3. Race；
4. 核心 Flow；
5. 高级 Flow。

高级 Flow 必须补齐真实语义：

- Best-of-N：Adaptive N + Normalize + Consensus；
- Propose/Critique/Revise：结构化 Critic Issues + 失败策略；
- Map-Reduce：Planner + Bounded Expand + Specialists + Reducer；
- Dual Path：唯一 Tool-call Owner；
- Shadow：Background Lane + EvaluationEvent。

退出条件：每个 Flow 具备 Schema、Compiler、Bounds、Explain、Golden 和 Execution Test。

### W7｜Admin API 与完整 CLI

工作：

- `/admin/v1/validate|plan|preview`；
- Runtime apply/status/rollback/export；
- events/provider/account status；
- config migrate/diff；
- samples build/import/export；
- admin auth 和独立 listener。

退出条件：没有 Panel 时，CLI 已能完成 Core 的全部必要管理。

### W8｜Panel MVP

Panel 只在 W2、W4、W5、W7 Contract 稳定后开始。

退出条件：

- Panel 不复制算法；
- Panel 停止不影响 `/v1`；
- Publish 只发送完整 Manifest；
- Core 再次校验后才原子切换；
- SQLite 不进入 Core 热路径。

### W9｜可选原生 Adapter 与治理增强

按真实需求选择：

- Native Anthropic；
- Native Gemini；
- hashed API Key lifecycle；
- 更细 AccessProfile；
- OTLP / 外部 Event Store。

这些不是 W0–W8 的前置条件。

### W10｜Legacy 删除与发布准备

删除：

- 根目录旧业务引擎；
- 旧 `RouteConfig` 联合体；
- 旧 flow switch；
- 旧 dry-run；
- Metrics/Health 混合结构；
- 长期兼容的双 Runtime。

发布门槛：

- Core-only Quick Start；
- Core + Panel 部署说明；
- Runtime Manifest Reference；
- OpenAI Compatibility / Loss Matrix；
- Flow Contracts；
- Scheduler defaults；
- Security / Operations；
- cross-platform package；
- Docker smoke；
- `v0.1.0-rc`。

---

## 17. 建议的首批 PR

### PR 01｜docs: adopt v1 baseline and current golden fixtures

只做：

- 将文档纳入正式目录；
- 建立当前 Route/Flow/Responses Golden；
- 不改变运行行为。

### PR 02｜fix: remove planning side effects and duplicate shadow calls

只做：

- BUG-001～BUG-004；
- focused tests；
- 必要的 BUG-005/BUG-006 配置语义收口。

### PR 03｜feat: add request and attempt evidence contracts

只做：

- `request_id`；
- Event structs；
- no-op/recording sink；
- legacy engine Attempt instrumentation；
- 不改变路由结果。

### PR 04｜feat: add runtime manifest v1 and immutable snapshot compiler

只做：

- 六层资源模型；
- Contract Schema；
- compiler；
- digest；
- last-known-good；
- 旧配置迁移器。

### PR 05 以后

按 W3～W10 顺序拆分。不要在 PR 01～04 中提前加入 Panel、SQLite 热路径、Native Anthropic/Gemini 或企业用户体系。

---

## 18. Traceability Seed

| Trace ID | 来源 | 决策/任务 | 验证 | 状态 |
|---|---|---|---|---|
| ARCH-001 | 当前 XRouter + v1 docset | Core/CLI/Panel 分离 | Core-only、Panel-down tests | 已设计 |
| DOM-001 | AI Gateway 对照 + failure-domain 需求 | Provider 与 Account 分离 | schema/ref/account scheduling tests | 已设计 |
| ARCH-002 | 当前 Judge/dry-run 耦合 | Pure Planner + explicit Probe Node | zero-call plan test | 已设计 |
| ARCH-003 | 当前局部 semaphore/shadow goroutine | 统一 Admission/Scheduler | limiter/lease/race tests | 已设计 |
| ARCH-004 | 当前宽 RouteConfig | Runtime Manifest + compiler + Snapshot | invalid apply/atomic swap tests | 已设计 |
| ARCH-005 | Request/Attempt 对照缺口 | 五类 Runtime Event | correlation/redaction/drop tests | 已设计 |
| ARCH-006 | 当前 provider.go 协议混合风险 | Southbound Adapter Registry | protocol golden/loss tests | 已设计 |
| DEC-013 | UI 会固化不稳定 Schema | Panel 延后至 Contract 稳定 | Panel contract tests | 已设计 |
| TASK-001 | W0 | 纳入文档与当前 Golden | docs gate + golden replay | 待实施 |
| TASK-002 | W0 | 修复已确认 P0 | focused Go tests | 待实施 |
| TASK-003 | W1 | Event/Attempt 骨架 | instrumentation invariance tests | 待实施 |
| TASK-004 | W2 | Manifest/Account/Snapshot | compiler and revision tests | 待实施 |

执行开始后，应为每一行补充 PR、Commit、实际命令、结果和状态，不得仅凭文件存在标记完成。

---

## 19. 需要进入 LLD/SPEC 的问题

以下问题不改变本文的总体方向，但实现前需要在对应切片中固定：

| ID | 问题 | 应落位置 |
|---|---|---|
| Q-001 | Manifest JSON/YAML canonicalization 与 digest 规则 | Runtime Contract SPEC |
| Q-002 | Core-managed `state_dir` 的文件布局、锁和恢复流程 | Runtime LLD / Operations |
| Q-003 | Health/Breaker/Cooldown 状态机阈值 | Scheduler SPEC |
| Q-004 | Account priority 与 weighted selection 的准确算法 | Deployment Scheduler SPEC |
| Q-005 | Event buffer 容量、丢弃优先级和 shutdown flush | Telemetry LLD |
| Q-006 | Streaming TTFB/TTFT/usage 的精确边界 | Protocol/Telemetry SPEC |
| Q-007 | AccessProfile 的第一版字段和 override 白名单 | Auth/Admin API SPEC |
| Q-008 | Panel 前端技术栈和 SQLite migration 工具 | Panel LLD；不得反向影响 Core Contract |
| Q-009 | Native Anthropic/Gemini 的业务优先级 | 独立 Provider Adapter SPEC |

不得因这些细节尚未确定而提前改变产品边界，也不得在代码中隐式作出不可兼容决定。

---

## 20. 最终完成定义

```text
迁移完成
≠ 文件已经移动
≠ Panel 页面已经能打开
≠ 某个 Flow 名称已经存在

迁移完成
= 产品边界稳定
+ 六层资源模型可严格校验
+ Planner 零副作用
+ Plan 有静态上界
+ 所有外部调用经过 Scheduler
+ 每次 Attempt 可追踪
+ Runtime 可原子发布和回滚
+ Core 无 Panel 可独立运行和重启
+ 所有公开 Flow 具备真实语义
+ Golden / race / protocol / smoke 验证通过
+ Legacy 已删除
```

最终目标不是“功能最多的网关”，而是：

> **让调用方只通过 `model ID` 表达策略意图，由 XRouter 在明确的能力、预算、容量、故障域和算法契约内生成并执行可解释计划，同时以最小必要的运行证据持续改进策略。**

后续开发的默认顺序为：

```text
冻结与修错
→ Attempt Evidence
→ Provider/Account + Runtime Snapshot
→ Direct Adapter
→ Pure Planner
→ Admission/Scheduler
→ Affinity/Race/Flow
→ Admin API/CLI
→ Panel
→ 可选原生 Adapter/治理增强
→ Legacy 删除与发布
```

这一路线保留 XRouter 的算法差异化，吸收成熟网关在账号、准入、调用证据和控制面上的有效机制，同时避免过早进入企业身份、正文合规、数据库热路径和动态插件市场。
