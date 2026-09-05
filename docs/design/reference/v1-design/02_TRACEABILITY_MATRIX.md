# 02｜目标可追溯矩阵

- 文档状态：Current → Target Mapping
- 当前基线：`main@61db4db`
- 目标版本：`xrouter/v1`

## 1. 目的

本矩阵用于防止重构偏离原始项目目标。每一项目标都必须能够追溯到：

```text
原始目标
→ 当前实现位置
→ 当前状态
→ 目标模块
→ 目标测试
```

## 2. 核心目标追溯

| 原始目标 | 当前实现 | 当前状态 | v1 目标模块 | 必须测试 |
|---|---|---|---|---|
| `model ID` 是策略入口 | `router.go` | 已实现 exact/prefix/target/default/unknown | `core/routing/resolver` | Exact 优先、最长前缀、未知策略 |
| Direct 不改 Prompt | `provider.go`、Direct Route | 基本成立 | `core/server/direct`、`core/provider` | 请求字段差异仅限 model/private fields |
| Smart Router 默认单模型 | `auto.go` | 已实现 | `core/routing/scoring` | 一次规划只选一个 Model Candidate |
| Tools / Vision / JSON 先硬过滤 | `auto.go` | 已实现基础版 | `core/routing/eligibility` | 不兼容 Target 永不因高分进入 |
| 任务、成本、延迟、可靠性综合选模 | `auto.go` | 已有静态相对评分 | `core/routing/scoring` | 分项公式、绝对尺度、确定性排序 |
| Router Judge 只做路由 | `judge.go` | 已有，但与规划耦合 | `core/probe/router_judge` + `executor` | plan 零调用，preview 可调用，候选受限 |
| Prefix Cache BK | `prefix_cache.go` | 已有 Hash/TTL/CachedTokens | `core/affinity` + `state/affinity` | 不存原文、强弱证据分开、过载不锁死 |
| Session Sticky | `sticky.go` | 已实现内存版 | `state/sticky` | TTL、健康与软负载上限 |
| Fallback | `provider.go`、`router.go` | 已实现 retryable fallback | `core/routing/fallback` + `executor` | 跨故障域、多级、不可重试错误不继续 |
| MoA Parallel Synthesize | `moa.go` | 已实现 | `flow/parallel_synthesize` | Quorum、Partial、Reducer、上限 |
| 十类 MoV | `mov.go` | 名称齐全，部分简化 | `flow/*` 编译器 | 每个 Flow 合约和 Plan Golden |
| Race / Boundary Guard | `race.go` | 已实现较多 | `guards/*` + `executor/race` | Acceptance 与 Selection 分离 |
| Responses Native / Shim | `responses.go` | 已实现有限兼容 | `protocol/openai/responses` | Native state、Shim loss boundary、嵌套输入 |
| Shadow Evaluation | `listeners.go`、`mov.go` | 只有调用与指标，且可能重复 | `executor/shadow` + `telemetry/evaluation` | 每个节点一次、非阻塞、事件完整 |
| Request Override | `controls.go` | 功能宽，边界过松 | Route 级 `allow_overrides` | 只能缩小范围或修改明确允许字段 |
| Dry-run / Explain | `router.go` | 已有但副作用边界不纯 | `plan` / `preview` / `execute` 三模式 | plan 零外部调用，preview 不回答 |
| 单二进制自托管 | 根 Go module | 已实现 | `cmd/xrouter` | 无 Panel 可独立启动 |
| Panel 可选 | 尚无 | 缺失 | `cmd/xrouter-panel` | Panel 停止不影响 Core |
| 统一调度 | 各 Flow 局部并发 | 缺失 | `core/scheduler` | 全局/Provider/Target/Request Budget |
| 算法可运营 | 文档、示例、指标分散 | 不完整 | Panel + Events + Runtime Revision | Preview、Publish、Rollback、Decision View |

## 3. 当前文件迁移矩阵

| 当前文件 | 当前职责 | 目标去向 | 迁移方式 |
|---|---|---|---|
| `main.go` | 启动与参数 | `cmd/xrouter/main.go` | 只保留命令装配 |
| `server.go` | HTTP、鉴权、运行对象 | `core/server/*` | Handler 与 Runtime 装配拆开 |
| `types.go` | 全部领域和配置类型 | `contract/*`、`core/config/*`、`core/plan/*` | 删除统一巨型类型文件 |
| `config.go` | JSON、默认值、校验 | `core/config/decode/normalize/validate/compile` | 改为严格版本化编译 |
| `controls.go` | 请求覆盖 | `protocol/openai/controls` + Route Policy | 改为白名单和只允许安全降级 |
| `router.go` | 解析、规划、执行 | `routing/resolver/finalize`、`plan/compiler`、`executor` | 彻底分离纯规划与调用 |
| `auto.go` | 特征、过滤、评分 | `routing/features/eligibility/scoring` | 特征只提取一次 |
| `judge.go` | Judge 调用 | `probe/router_judge` + `executor/judge` | 计划节点与真实调用分开 |
| `provider.go` | Provider、Target、HTTP | `provider/*` + `deployment/*` | Provider Kind、连接池和部署选择分开 |
| `responses.go` | Responses 兼容 | `protocol/openai/responses` | 显式能力和损失矩阵 |
| `moa.go` | Reference + Aggregator | `flow/parallel_synthesize` + `executor/fanout/reduce` | Flow 只编译 Plan |
| `mov.go` | Flow switch 与实现 | `flow/*.go` | 每个公开 Flow 一个编译器 |
| `race.go` | Race 和 Guard | `guards/*` + `executor/race` | Acceptance / Selection 分离 |
| `listeners.go` | Shadow / Listener | `executor/shadow` + `telemetry` | 统一节点和 Background Lane |
| `metrics.go` | 指标、健康、熔断 | `telemetry/metrics`、`state/health/breaker/load` | 状态与指标拆开 |
| `prefix_cache.go` | Prefix BK | `affinity/*` + `state/affinity` | Canonical Prefix、证据等级 |
| `sticky.go` | Session Sticky | `state/sticky` | 基本平移，加入软容量条件 |
| `util.go` | 通用 Helper | 各模块私有 helper | 不建立大型 util 包 |

## 4. 现有公开 Flow 迁移矩阵

| 当前 Flow ID | 当前状态 | v1 处理 | 是否保留 ID |
|---|---|---|---:|
| `parallel_synthesize_v1` | 真正 Reference + Aggregator | 增加多样性、Quorum、输出上限 | 是 |
| `parallel_judge_select_v1` | 真正生成候选并 Judge | 匿名、打乱、固定 Rubric、低置信度处理 | 是 |
| `best_of_n_self_consistency_v1` | 多副本后走 MoA | 改为 Adaptive N + Normalize + Consensus | 是 |
| `propose_critique_revise_v1` | 单 Critic 三段链 | 多 Critic + Issue Merge + 可选 Final Verify | 是 |
| `serial_chain_relay_v1` | 串行接力 | Stage Contract + 中间结果限制 | 是 |
| `map_reduce_specialists_v1` | 复用 Parallel Synthesize | 重写为 Planner + Bounded Expand + Specialists | 是 |
| `verify_then_escalate_v1` | Pass Boolean | pass/fail/abstain + Escalation Plan | 是 |
| `cascade_budget_v1` | 顺序直到合格 | Stage Budget + fresh_retry/improve_previous | 是 |
| `dual_path_tool_acting_v1` | Actor + 通用 Listener | 唯一 Tool-call Owner + Observer Contract | 是 |
| `shadow_evaluation_v1` | 后台调用，无完整评测 | Evaluation Event + Sink + Background Lane | 是 |

## 5. 目标模块与文档对应

```text
core/config
└── 04_DOMAIN_MODEL + 06_PRECOMPUTE_STANDARD + 09_RUNTIME_CONTRACTS

core/routing
└── 05_ALGORITHM_STANDARD

core/flow
└── 07_FLOW_CONTRACTS

core/scheduler
└── 08_SCHEDULER_STANDARD

core/plan
└── 05_ALGORITHM_STANDARD + 07_FLOW_CONTRACTS + 08_SCHEDULER_STANDARD

controlplane / panel
└── 09_RUNTIME_CONTRACTS + 10_CORE_PANEL_CLI_EXTENSIONS

tests
└── 12_TEST_AND_GOLDEN_STANDARD
```

## 6. 迁移完成判定

一个原始能力只有同时满足以下条件，才算完成迁移：

```text
功能存在
+ 目标文档有精确定义
+ 配置可严格校验
+ Plan 可计算上界
+ Explain 可说明决策
+ Golden Case 可回归
+ Runtime Event 可追踪
```

仅仅把代码移动到新目录，不算完成迁移。
