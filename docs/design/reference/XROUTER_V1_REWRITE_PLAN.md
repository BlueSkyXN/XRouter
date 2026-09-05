# XRouter v1 重写计划（Pre-release）

> 文档版本：`2026-09-03.r1`  
> 文档状态：**Recommended Rewrite Baseline / 后续重写默认基线**  
> XRouter 当前代码基线：`main@61db4db6052b78c3a3c44a7d70d700e9947ead0e`  
> 目标版本：`xrouter/v1`  
> 前提：**项目尚未正式发布，不需要考虑旧版本兼容性**  
> 适用范围：重写路线、Phase 划分、PR 边界和阶段验收  
> 不替代：模块级 LLD、正式 JSON Schema、OpenAPI、具体任务卡和发布验收记录

---

## 0. 如何使用本文

本文基于 `XROUTER_V1_LATEST_TARGET_DESIGN.md`，针对"pre-release 可以大胆重构"的前提做了关键调整：

- 从"渐进式迁移"改为"直接重写 + 功能保留"；
- 删除所有配置迁移器相关段落；
- 不维护双轨，每个 Phase 完成即清理旧代码；
- Legacy 删除分散到每个 Phase 末尾，而非统一放到最后。

证据边界：

- XRouter 当前事实已在本地重新核对，当前 `HEAD` 仍为 `61db4db`。
- 架构设计、领域模型、Contract 详细设计继承自 `XROUTER_V1_LATEST_TARGET_DESIGN.md`。
- 算法、Flow、Scheduler、测试规范继承自 `local/xrouter-v1-docset/`。

优先级规则：

```text
本文件
└── 决定重写路线、Phase 划分和 PR 边界

XROUTER_V1_LATEST_TARGET_DESIGN.md
└── 提供架构、领域模型、Contract 详细设计

local/xrouter-v1-docset/docs/v1-design/*
└── 提供算法、Flow、Scheduler、Contract 和测试的详细规范

当前仓库 README / docs / code
└── 描述 main@61db4db 的已实现行为
```

若本文与旧文档在以下方面冲突，以本文为准：

- 配置迁移策略（本文：直接重写，不写迁移器）；
- 双轨维护（本文：不维护，改完即替换）；
- Legacy 删除时机（本文：分散到每个 Phase 末尾）。

本文标记为"推荐重写基线"，含义是：**除非后续通过新 ADR 明确变更，重写开发默认按本文推进；但它不虚构已经获得的发布批准、实现完成度或测试结果。**

---

## 1. 核心调整

### 1.1 策略变化

| 维度 | 原 docset (W0–W10) | 本文 (Phase 0–9) |
|---|---|---|
| 策略 | 先建新引擎，再删旧引擎 | 直接改旧引擎，每个 Phase 完成即清理 |
| 配置 | 写迁移器，诊断式转换 | 直接按六层模型重写 `config.example.json` + `types.go` |
| 双轨维护 | W0–W9 期间旧引擎仍运行 | 不维护双轨，改完即替换 |
| Legacy 删除 | W10 统一删除 | 分散到每个 Phase 末尾 |
| Golden 目的 | 防止回归 | 确保新实现达到预期行为基线 |
| PR 04 | 包含旧配置迁移器 | 删除迁移器，直接实现新 schema |

### 1.2 作废的旧内容

以下内容从新设计基线中删除，不再执行：

- `XROUTER_V1_LATEST_TARGET_DESIGN.md` §7.3 "配置迁移原则"整节；
- W2 "旧 JSON 一次性迁移命令"；
- PR 04 "旧配置迁移器"；
- BUG-005 "prefix_cache.weight 与 Smart Weight 语义重复需在配置迁移前收口"（直接改，不用过渡期）；
- 所有"迁移期保留现有 env/inline 能力"的表述；
- 所有"诊断式迁移"、"不能静默猜测"的迁移器约束。

### 1.3 保留的设计基线

以下内容仍然是设计基线，继承自 `XROUTER_V1_LATEST_TARGET_DESIGN.md`：

- **六层资源模型**：Provider / UpstreamAccount / Model / Target / Pool / Route；
- **5 类 Event 模型**：RequestEvent / DecisionEvent / PlanEvent / AttemptEvent / EvaluationEvent（不引入 UsageEvent）；
- **Core 重启后的配置恢复边界**：File-managed Mode + Core-managed Revision Mode（state_dir）；
- **CLI 边界收口**：Local Mode 用 Contract DTO，Remote Mode 只调 Admin API；
- **Panel 延后**：在 Contract、Planner、Scheduler 稳定后开发；
- **v1 不做的清单**：多租户组织、SSO/LDAP、计费、内容合规、Lab/Worker/Operator、任意 DAG、动态 Plugin；
- **前 4 个 PR 的硬边界**：但内容调整（见 §4）。

---

## 2. 必须保留的功能清单

以下能力是当前 XRouter 的产品价值，不是历史包袱。重写过程中必须保留功能，但实现可以按新架构重写：

### 2.1 核心路由能力

- Direct Alias（信任基线，不改写 prompt/messages/tools）；
- Smart Router（默认单模型选择器）；
- Router Judge（显式配置的候选评分）；
- Prefix Cache bookkeeping（hash/target/provider/last_seen/hit count/cached-token evidence）；
- Sticky（会话亲和性）；
- unknown model policy（显式控制 passthrough）。

### 2.2 多模型编排

- MoA（Mixture of Agents）；
- 十类公开 MoV Flow：
  - `parallel_synthesize_v1`
  - `parallel_judge_select_v1`
  - `best_of_n_self_consistency_v1`
  - `propose_critique_revise_v1`
  - `serial_chain_relay_v1`
  - `map_reduce_specialists_v1`
  - `verify_then_escalate_v1`
  - `cascade_budget_v1`
  - `dual_path_tool_acting_v1`
  - `shadow_evaluation_v1`
- Race / Boundary Guard（可观测信号防护）；
- Shadow / Listener（后台评估）。

### 2.3 协议兼容

- `/v1/chat/completions`；
- `/v1/responses`（shim，显式 loss boundary）；
- `/v1/models`；
- `/healthz`；
- `/metrics`；
- 受保护的 debug/admin endpoint。

### 2.4 运行与发布基础

- 非 root Docker；
- 静态 Go binary；
- `-trimpath` 和版本注入；
- OCI source/version/revision labels；
- CI / smoke / package 基础。

### 2.5 可以砍掉的功能

（需要你确认：以下功能是否全部保留，还是有可以砍的？）

- 当前暂无明确可砍功能；
- 若有，应在 Phase 0 之前明确，避免重写后才发现不需要。

---

## 3. Phase 划分（Phase 0–9）

### Phase 0：新 config schema 设计 + types.go / config.go 重写

**工作：**

- 设计六层资源模型的 JSON schema：
  - Provider（厂商/协议族 + Adapter 能力）；
  - UpstreamAccount（具体账号 + BaseURL + CredentialRef + Priority + Capacity + Health）；
  - Model（逻辑能力与质量画像，与账号无关）；
  - Target（Model 在 Account 上的可执行绑定）；
  - Pool（Model Pool / Deployment Pool）；
  - Route（客户端可见 model ID 的策略入口）；
- 直接重写 `config.example.json`，不写迁移器；
- 重写 `types.go` / `config.go`，删除旧字段（`ProviderConfig` / `TargetConfig` 联合体）；
- 更新 `config.go` validation 逻辑；
- 更新所有依赖配置的 Go 文件（`router.go` / `auto.go` / `provider.go` 等）。

**退出条件：**

- 新 schema 能解析，`config.example.json` 可运行；
- 旧字段全部删除，代码中无 `ProviderConfig` / `TargetConfig` 残留；
- `go test ./...` 通过（测试可能需要重写，但不依赖旧 schema）；
- `make build` 通过，`./dist/xrouter -version` 可运行。

**可删除的旧代码：**

- `types.go` 中的 `ProviderConfig` / `TargetConfig` 定义；
- `config.go` 中的旧 validation 逻辑；
- 所有直接引用旧字段的代码路径。

---

### Phase 1：P0 bug 修复（BUG-001~004）

**工作：**

- **BUG-001**：`dry_run` 不调用 Router Judge
  - 修改 `router.go` 调用顺序，在 `resolve` 之前检查 `DryRun`；
  - 或修改 `auto.go` 候选评分逻辑，`DryRun` 时跳过 Judge 调用；
  - 增加 focused test：`dry_run=true` 时不产生上游 Judge 调用。

- **BUG-002**：`judge_enabled` 可从请求启用
  - 修改 `auto.go` 条件分支，请求中的 `JudgeEnabled=true` 可以覆盖 Route 默认关闭；
  - 增加 focused test：Route 默认 `judge.enabled=false`，请求传 `judge_enabled=true` 时进入 Judge。

- **BUG-003**：`shadow_evaluation_v1` 不重复触发 Shadow
  - 修改 `mov.go` Flow 内部逻辑，删除 `launchShadowCalls` 调用；
  - 或修改通用 MoV Handler，检测到 Flow 已处理 Shadow 时跳过；
  - 增加 focused test：`shadow_evaluation_v1` 只产生一次 Shadow 调用。

- **BUG-004**：Responses `input[].content[]` 正文提取
  - 修改 `auto.go` `contentToText` 函数，递归读取 `input[]` 中 message object 的 `content[]`；
  - 增加 focused test：Responses 嵌套输入的正文特征提取完整；
  - 图像问题如需修，先加失败用例证明，再修复。

**退出条件：**

- BUG-001~004 的 focused tests 全部通过；
- 图像问题如需修，有失败用例证明；
- `go test ./...` 通过；
- 现有 Direct/Smart/Responses/MoV/Race 基线可重复。

**可删除的旧代码：**

- 无（bug 修复不涉及删除，只涉及修正逻辑）。

---

### Phase 2：Event/Attempt 骨架

**工作：**

- 全链路 `request_id` 生成和传播；
- 定义 Event Envelope 和 5 类 Event：
  - `RequestEvent`（请求开始/完成、最终状态、总时延、聚合 Usage）；
  - `DecisionEvent`（Route 匹配、候选通过/淘汰、Model/Flow 选择原因）；
  - `PlanEvent`（Typed Plan、Variant、静态上界、预算、降级原因）；
  - `AttemptEvent`（每次 Probe/Model/Reference/Judge/Verifier/Reducer/Shadow 上游调用）；
  - `EvaluationEvent`（Shadow、Judge Select、Verifier、Guard、离线评测结果）；
- 定义 no-op / recording sink；
- 为 direct/fallback/judge/reference/reducer/race/shadow/listener 分配 Attempt；
- 记录 status、typed error、duration、usage source；
- Usage 两层归属：
  - `AttemptEvent` 记录单次 normalized usage；
  - `RequestEvent.completed` 记录请求级聚合 usage 与 cost。

**退出条件：**

- 一次请求产生的所有真实上游调用可完整关联；
- Event instrumentation 不改变旧 Golden 路由结果（除非 Phase 1 已修正）；
- Sink 失败不影响响应；
- 默认不保存 Prompt、Messages、Tool Arguments、完整 Response。

**可删除的旧代码：**

- 无（Event 骨架是新增，不涉及删除）。

---

### Phase 3：Manifest Compiler + Immutable Snapshot

**工作：**

- 正式 JSON Schema / OpenAPI / Event Schema（机器可校验）；
- Manifest 编译流程：
  - Strict Decode；
  - Normalize；
  - Validate；
  - Resolve References；
  - Detect Cycle / Conflict；
  - Compile Index / Plan Bounds；
  - Compute Revision Digest；
  - Immutable Runtime Snapshot；
  - Atomic Swap；
- File-managed Mode：从挂载的 Runtime Manifest 启动；
- Core-managed Revision Mode：在 `state_dir` 原子保存 last-known-good Manifest；
- `state_dir` 文件布局、锁和恢复流程（Q-002）；
- Manifest canonicalization 与 digest 规则（Q-001）。

**退出条件：**

- 未知字段、悬空引用、循环、非法 Flow 和越界预算 fail closed；
- 同内容得到同 digest；
- 失败 apply 不改变 active Revision；
- Core 可从最后有效 Manifest 重启；
- `state_dir` 是文件级 Revision 存储，不是请求热路径数据库。

**可删除的旧代码：**

- `config.go` 中的旧配置加载逻辑（如果 Phase 0 未完全删除）；
- 所有直接修改在线配置的代码路径（改为通过 Manifest apply）。

---

### Phase 4：Pure Planner + 两阶段 Smart Router

**工作：**

- Route Resolver；
- Canonical Request / Features；
- Hard Eligibility；
- Model Routing（阶段一）：
  - Task / Complexity / Risk；
  - Hard Capabilities；
  - Context / Max Output；
  - Quality Prior；
  - Cost / Latency Budget；
  - Rule / Semantic / Judge Evidence；
- Probe Planner（Semantic Probe 和 Router Judge 编译为显式 Probe Node）；
- Deployment candidates（阶段二）：
  - Account Priority / Capacity；
  - Target Availability；
  - Health / Breaker / Cooldown；
  - Failure Domain；
  - Current Load；
  - Session Affinity；
  - Prefix Cache Affinity；
- Fallback diversification；
- Multi-model Activation；
- Typed Plan Compiler；
- `plan` / `preview` / `execute` 三种模式；
- `xrouter plan` / `preview` CLI 子命令。

**退出条件：**

- `plan` 零外部调用；
- score component 可解释；
- Hard Filter 不被 Rule/Probe/Judge 绕过；
- Responses 嵌套输入参与特征；
- Model 与 Account 动态状态不混用；
- 动态账号负载不污染 Model 的任务质量画像。

**可删除的旧代码：**

- `router.go` / `auto.go` 中的旧评分逻辑（如果与新 Planner 重复）；
- 所有直接调用上游的规划代码（改为通过 Scheduler）。

---

### Phase 5：Admission + Account Scheduler

**工作：**

- Request Admission：
  - Global request concurrency；
  - AccessProfile concurrency；
  - Route concurrency；
  - Bounded queue；
  - Queue timeout / typed rejection；
- Upstream Call Scheduler：
  - Global call concurrency；
  - Provider concurrency；
  - Account concurrency；
  - Target concurrency；
  - Per-request max calls / parallel calls；
  - Estimated cost；
  - Deadline；
  - Intermediate memory；
  - Background capacity；
- 工作优先级：
  - Essential（Primary / Acting Model / Required Reducer / Verifier / Required Fallback）；
  - Enhancement（Semantic Probe / Router Judge / Extra Reference / Critic / Hedge Attempt）；
  - Background（Shadow / Posthoc Evaluation）；
- Lease Acquire / Release；
- Health / Breaker / Cooldown / Load 状态机（Q-003）；
- Account priority 与 weighted selection 算法（Q-004）；
- Deployment Scheduler；
- Plan Variant selection；
- Plan Degradation（Full → Reduced → Single Strong → Single Fast or Reject）。

**退出条件：**

- 所有外部调用经过 Scheduler；
- cancel、timeout、panic-safe 路径释放 Lease；
- Account 满载/冷却时无竞态切换；
- Background 不抢占 Essential；
- queue 和 attempt timing 可观测；
- 降级必须选择预先验证的 Plan Variant，不能在运行时任意删节点。

**可删除的旧代码：**

- `race.go` / `mov.go` 中的局部 semaphore / goroutine 管理（改为统一 Scheduler）；
- 所有直接启动 goroutine 调用上游的代码路径。

---

### Phase 6：Flow 迁移（保留功能，按 Typed Plan 重写）

**工作：**

- Sticky / Prefix Affinity 迁移；
- Guard Registry 迁移；
- Race 迁移；
- 核心 Flow 迁移：
  - `parallel_synthesize_v1`；
  - `parallel_judge_select_v1`；
  - `serial_chain_relay_v1`；
  - `cascade_budget_v1`；
- 高级 Flow 迁移（必须补齐真实语义）：
  - `best_of_n_self_consistency_v1`：Adaptive N + Normalize + Consensus；
  - `propose_critique_revise_v1`：结构化 Critic Issues + 失败策略；
  - `map_reduce_specialists_v1`：Planner + Bounded Expand + Specialists + Reducer；
  - `dual_path_tool_acting_v1`：唯一 Tool-call Owner；
  - `shadow_evaluation_v1`：Background Lane + EvaluationEvent；
  - `verify_then_escalate_v1`；
- 每个 Flow 必须具备：
  - Config Schema；
  - Flow Compiler；
  - Static Bounds；
  - Explain；
  - Golden Plan；
  - Execution Test。

**退出条件：**

- 每个 Flow 具备 Schema、Compiler、Bounds、Explain、Golden 和 Execution Test；
- 用户不能任意拼装 DAG；
- 新增 Flow 必须提供完整规范。

**可删除的旧代码：**

- `mov.go` / `moa.go` / `race.go` 中的旧 Flow 实现（如果与新 Typed Plan 重复）；
- 所有硬编码的 Flow switch 逻辑。

---

### Phase 7：Admin API + 完整 CLI

**工作：**

- `/admin/v1/validate|plan|preview`；
- Runtime apply/status/rollback/export；
- events / provider / account status；
- config migrate（此时是"格式化"而非"兼容迁移"）；
- samples build/import/export；
- admin auth 和独立 listener（默认 loopback）；
- CLI 子命令：
  - `xrouter serve`；
  - `xrouter validate`；
  - `xrouter plan`；
  - `xrouter preview`；
  - `xrouter doctor`；
  - `xrouter version`；
  - `xrouter config migrate|format|diff`；
  - `xrouter runtime status|apply|rollback|export`；
  - `xrouter samples build|import|export`；
- CLI Local Mode：通过 Contract DTO 调用同一 Kernel application service；
- CLI Remote Mode：只调用 Core Admin API。

**退出条件：**

- 没有 Panel 时，CLI 已能完成 Core 的全部必要管理；
- Admin API 优先独立监听地址，默认 loopback；
- `/healthz` 可公开，其余 debug、metrics、admin 按配置鉴权。

**可删除的旧代码：**

- `main.go` 中的旧 flag 解析（只有 `-config` 和 `-version`）；
- 所有直接修改配置的 HTTP endpoint（改为通过 Admin API）。

---

### Phase 8：Panel MVP

**工作：**

- Panel 只在 W2、W4、W5、W7 Contract 稳定后开始；
- Draft / Revision 管理；
- Provider / Account / Model / Target / Pool 管理；
- Route / Policy / Flow / Prompt / Sample 管理；
- Validate / Plan / Preview / Publish / Rollback；
- 近期 Event 和 Provider/Account 状态查看；
- SQLite 单机存储；
- Panel Control Plane API（面向 Web UI）；
- Panel 必须把完整 Manifest 交给 Core Admin API；
- 不得通过私有数据库连接、共享内存或零散字段 Patch 修改 Core。

**退出条件：**

- Panel 不复制算法；
- Panel 停止不影响 `/v1`；
- Publish 只发送完整 Manifest；
- Core 再次校验后才原子切换；
- SQLite 不进入 Core 热路径；
- Panel 数据库不可用时，Core 使用 last-known-good Snapshot 继续运行。

**可删除的旧代码：**

- 无（Panel 是新增，不涉及删除）。

---

### Phase 9：清理 + Golden + 发布准备

**工作：**

- 删除所有 Legacy 代码（此时应该已经很少）；
- 完整 Golden fixtures：
  - Route / Flow / Responses / Streaming / Tools / Error；
  - Chat / Responses / Streaming / Tools / Error Loss Matrix；
- cross-platform package；
- Docker smoke；
- 文档：
  - Core-only Quick Start；
  - Core + Panel 部署说明；
  - Runtime Manifest Reference；
  - OpenAI Compatibility / Loss Matrix；
  - Flow Contracts；
  - Scheduler defaults；
  - Security / Operations；
- `v0.1.0-rc` 发布准备。

**退出条件：**

- 所有公开 Flow 具备真实语义；
- Golden / race / protocol / smoke 验证通过；
- Legacy 已删除；
- Core-only 与 Core + Panel 独立制品；
- `v0.1.0-rc` 可发布。

**可删除的旧代码：**

- 根目录旧业务引擎（如果还有残留）；
- 旧 `RouteConfig` 联合体（如果还有残留）；
- 旧 flow switch（如果还有残留）；
- 旧 dry-run（如果还有残留）；
- Metrics/Health 混合结构（如果还有残留）；
- 长期兼容的双 Runtime（如果还有残留）。

---

## 4. 前 4 个 PR 调整

### PR 01：docs: adopt v1 rewrite baseline and current golden fixtures

**只做：**

- 将本文档和 `XROUTER_V1_LATEST_TARGET_DESIGN.md` 纳入正式 `docs/v1-design/`；
- 建立当前 Route/Flow/Responses Golden（行为基线，目的是"确保新实现达到预期行为"，而非"防止回归"）；
- 不改变运行行为。

**退出条件：**

- 文档纳入仓库，`local/` 不再是唯一来源；
- Golden fixtures 可重复；
- `scripts/check-docs.sh` 通过。

---

### PR 02：feat: rewrite config schema with six-layer resource model

**只做：**

- Phase 0 全部内容；
- 新 `config.example.json`（六层模型）；
- 新 `types.go` / `config.go`；
- 删除旧字段（`ProviderConfig` / `TargetConfig` 联合体）；
- 更新所有依赖配置的 Go 文件。

**退出条件：**

- 新 schema 能解析，`config.example.json` 可运行；
- 旧字段全部删除；
- `go test ./...` 通过；
- `make build` 通过。

---

### PR 03：fix: remove planning side effects and duplicate shadow calls

**只做：**

- Phase 1 全部内容（BUG-001~004）；
- focused tests；
- 图像问题如需修，先加失败用例证明。

**退出条件：**

- BUG-001~004 的 focused tests 全部通过；
- `go test ./...` 通过；
- 现有 Direct/Smart/Responses/MoV/Race 基线可重复。

---

### PR 04：feat: add request and attempt evidence contracts

**只做：**

- Phase 2 全部内容；
- `request_id` 全链路；
- Event structs（5 类）；
- no-op / recording sink；
- Attempt instrumentation；
- 不改变路由结果（除非 PR 03 已修正）。

**退出条件：**

- 一次请求产生的所有真实上游调用可完整关联；
- Event instrumentation 不改变旧 Golden 路由结果；
- Sink 失败不影响响应；
- `go test ./...` 通过。

---

### PR 05 以后

按 Phase 3–9 顺序拆分。不要在 PR 01–04 中提前加入 Panel、SQLite 热路径、Native Anthropic/Gemini 或企业用户体系。

---

## 5. 开放问题（Q-001 ~ Q-009）

以下问题不改变本文的总体方向，但实现前需要在对应切片中固定：

| ID | 问题 | 应落位置 | Phase |
|---|---|---|---|
| Q-001 | Manifest JSON/YAML canonicalization 与 digest 规则 | Runtime Contract SPEC | Phase 3 |
| Q-002 | Core-managed `state_dir` 的文件布局、锁和恢复流程 | Runtime LLD / Operations | Phase 3 |
| Q-003 | Health/Breaker/Cooldown 状态机阈值 | Scheduler SPEC | Phase 5 |
| Q-004 | Account priority 与 weighted selection 的准确算法 | Deployment Scheduler SPEC | Phase 5 |
| Q-005 | Event buffer 容量、丢弃优先级和 shutdown flush | Telemetry LLD | Phase 2 |
| Q-006 | Streaming TTFB/TTFT/usage 的精确边界 | Protocol/Telemetry SPEC | Phase 2 |
| Q-007 | AccessProfile 的第一版字段和 override 白名单 | Auth/Admin API SPEC | Phase 5 |
| Q-008 | Panel 前端技术栈和 SQLite migration 工具 | Panel LLD；不得反向影响 Core Contract | Phase 8 |
| Q-009 | Native Anthropic/Gemini 的业务优先级 | 独立 Provider Adapter SPEC | Phase 9 或延后 |

**删除的问题：**

- 原 Q-XXX "配置迁移诊断逻辑"（本文不写迁移器）；
- 原 Q-XXX "旧 fallback 顺序如何转换成 Pool/Policy"（直接按新 schema 设计）。

不得因这些细节尚未确定而提前改变产品边界，也不得在代码中隐式作出不可兼容决定。

---

## 6. 最终完成定义

```text
重写完成
≠ 文件已经移动
≠ Panel 页面已经能打开
≠ 某个 Flow 名称已经存在

重写完成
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
+ config.example.json 按六层模型设计
+ 无配置迁移器残留
```

最终目标不是"功能最多的网关"，而是：

> **让调用方只通过 `model ID` 表达策略意图，由 XRouter 在明确的能力、预算、容量、故障域和算法契约内生成并执行可解释计划，同时以最小必要的运行证据持续改进策略。**

后续开发的默认顺序为：

```text
Phase 0  新 config schema + types.go 重写
→ Phase 1  P0 bug 修复
→ Phase 2  Event/Attempt 骨架
→ Phase 3  Manifest Compiler + Snapshot
→ Phase 4  Pure Planner + Smart Router
→ Phase 5  Admission + Scheduler
→ Phase 6  Flow 迁移
→ Phase 7  Admin API + CLI
→ Phase 8  Panel MVP
→ Phase 9  清理 + Golden + 发布
```

这一路线保留 XRouter 的算法差异化，吸收成熟网关在账号、准入、调用证据和控制面上的有效机制，同时避免过早进入企业身份、正文合规、数据库热路径和动态插件市场。**与旧 docset 的关键差异是：不维护双轨，不写迁移器，每个 Phase 完成即清理旧代码。**

---

## 附录：与旧文档的差异总结

| 维度 | `XROUTER_V1_LATEST_TARGET_DESIGN.md` | 本文 |
|---|---|---|
| 前提 | 假设需要渐进式迁移 | 明确 pre-release，不需要兼容 |
| 配置策略 | 写迁移器，诊断式转换 | 直接重写，不写迁移器 |
| 双轨维护 | W0–W9 期间旧引擎仍运行 | 不维护，改完即替换 |
| Legacy 删除 | W10 统一删除 | 分散到每个 Phase 末尾 |
| Phase 命名 | W0–W10 | Phase 0–9 |
| PR 02 | docs + Golden | feat: rewrite config schema |
| PR 04 | Manifest + 迁移器 | Manifest（无迁移器） |
| BUG-005 | 需在配置迁移前收口 | 直接改，不用过渡 |

本文不替代 `XROUTER_V1_LATEST_TARGET_DESIGN.md`，而是针对"pre-release 可以大胆重构"的前提做的路线调整。架构、领域模型、Contract 详细设计仍然继承自旧文档。
