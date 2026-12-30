# 09｜旧版能力逐项对照

[返回目录](README.md) · [实施任务](08_IMPLEMENTATION_PLAN.md) · [机器可读清单](CAPABILITY_MATRIX.json)

本表与 `CAPABILITY_MATRIX.json` 保留基线 `16230ff` 的 83 项分组对照及原始目标。下文的状态按当时的实现记录。新版本的可用能力和验证入口见[当前实施状态](../IMPLEMENTATION_STATUS.md)，原文可从各行的来源链接查阅。

状态：已实现＝当前描述的局部行为有代码；部分实现＝距离右列完整要求仍有缺口；目标待实现＝保留要求，不得按当前功能使用；本次修正＝这次有代码/文档/工具变化。

## 入口与资源

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-001 · Direct 不改 Prompt/生成参数 | **已实现**：固定目标映射，原生直连不套评分。 | 继续作为兼容基准。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-002 · Auto 默认单目标 | **已实现**：未获准不自动改为多模型。 | 激活必须明确，受协议与预算约束。 | A-00 / [00_PRODUCT_NORTH_STAR](reference/v1-design/00_PRODUCT_NORTH_STAR.md)；`router.go` |
| CAP-003 · Exact + 最长 Prefix | **已实现**：prefix 与 * 前缀统一比较，稳定 tie。 | 编译冲突及公开目标冲突按版本迁移。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-004 · 显式 Target 与 default 顺序 | **已实现**：公开 Target 在 default 前，禁用不透传。 | 保留当前公开 Target 可达性。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-005 · 显式未知模型策略 | **已实现**：不按 slash 猜 provider。 | 继续显式配置。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-006 · 请求目标覆盖与候选范围 | **已实现**：覆盖目标先解析，数量有限。 | 后续 Pool 范围不得扩张。 | A-01 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`controls.go` |
| CAP-007 · 六类资源定义 | **部分实现**：Provider/Account/Model/Target/Pool/Route 可描述。 | 所有关系参与真实两阶段执行。 | A-01 / [06_PRECOMPUTE_STANDARD](reference/v1-design/06_PRECOMPUTE_STANDARD.md)；`types.go` |
| CAP-008 · 禁用账号与能力覆盖 | **已实现**：disabled 不进解析，unset 与显式 false 区分。 | 新 compiled Model/Pool 继承相同行为。 | A-01 / [06_PRECOMPUTE_STANDARD](reference/v1-design/06_PRECOMPUTE_STANDARD.md)；`config.go` |

## 特征与选模

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-009 · 静态/在线共同特征 | **本次修正**：共用复杂度、tools/json/vision 判定。 | 生命周期内 AnalyzeOnce，增加完整任务信号。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`auto.go` |
| CAP-010 · Responses 嵌套文本 | **已实现**：保留旧交付的递归文本提取。 | 后续特征不丢 instructions/input。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`auto.go` |
| CAP-011 · 协议生成上限保留 | **本次修正**：读取两种协议 cap 与 json.Number。 | 预算估算不改客户端参数。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`planner.go` |
| CAP-012 · 复杂度版本与透明公式 | **部分实现**：two_stage_v1 特征一次分析，多任务信号加权复杂度；旧 v3 marker 公式仅存测试基线。 | Profile 归一化多信号版本。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`two_stage.go` |
| CAP-013 · 必需工具/图像/JSON条件 | **已实现**：当前协议能力与 required keyword 排除。 | 新增 JSON Schema/native-state 等细粒度条件。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`auto.go` |
| CAP-014 · Context/输出上限可行性 | **部分实现**：Auto/静态已按保守输入估算和显式输出cap筛选；完整多模态/历史/计划节点仍缺。 | 超上下文/输出上限的目标不可选。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`types.go` |
| CAP-015 · 原生 Responses 必需条件 | **部分实现**：流式/previous_response_id/conversation做原生硬过滤，有限shim拒绝不可表达结构。 | 选模前 native-required 过滤。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`responses.go` |
| CAP-016 · 任务质量向量 | **部分实现**：Model 级 quality_priors 与请求信号加权质量已参与 two_stage_v1 选模。 | 语义探测与持续质量评价仍缺。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`two_stage.go` |
| CAP-017 · 能力余量/模型不确定性 | **部分实现**：context_headroom 与模型/部署不确定性按 prior_strength 平滑参与评分。 | 完整能力余量字段仍待扩展。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`two_stage.go` |
| CAP-018 · Model → Pool → Target | **部分实现**：two_stage_v1 逻辑 Model 投票选模，执行期在节点候选部署内重选；Pool 范围校验已接通。 | 半开探针、TTFT、跨域备用仍缺。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`two_stage.go` |
| CAP-019 · 旧版权重与算术顺序 | **本次修正**：旧 Target-relative 公式移入测试基线，生产仅 two_stage_v1 固定尺度 Profile；score_normalization 被拒绝。 | 历史差分脚本继续保真校验。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`legacy_routing_test.go` |
| CAP-020 · 关键词 Any/All/Require | **本次修正**：静态解释与实际规则一致。 | 修正项封顶及版本化。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`auto.go` |
| CAP-021 · 确定性排序 | **部分实现**：同输入/观测/seed 下静态与在线排序一致；六位量化 + 确定性 tie-break。 | P2C seed 与快照重放的完整版本化。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`two_stage.go` |

## 部署与观测

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-022 · 显式 fallback | **已实现**：主候选排序后追加，不参与归一化。 | 跨故障域与费用/时间约束。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`auto.go` |
| CAP-023 · 不可重试错误停止 | **已实现**：普通不可重试4xx不继续备用。 | 全类错误归因与声明可接受输出策略。 | A-02 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`provider.go` |
| CAP-024 · 可靠性观测 | **部分实现**：EWMA排除取消/本地拒绝/普通客户端4xx；有冷却修正，不是校准概率。 | 归因后的 Beta 先验后验。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`metrics.go` |
| CAP-025 · TTFT/total p95 评分 | **目标待实现**：当前先验与 EWMA 指标，不是完整分位平滑。 | 分位统计、先验平滑与排队时间。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`metrics.go` |
| CAP-026 · 费用单位与请求估算 | **部分实现**：当前每1K价率，plan 只算价率指标。 | 明确单位、缓存费用、unknown价率、预期token。 | A-07 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`types.go` |
| CAP-027 · 同层 Weighted P2C | **部分实现**：最高可用 priority 层 + Weighted P2C 已接入实际非流式/流式派发；满载/本地拒绝重选已验收。 | 半开探针与 TTFT 仍未实现。 | A-02 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`two_stage_execute.go` |
| CAP-028 · 跨 failure domain 备用 | **目标待实现**：有字段，不保证第一备用跨域。 | 候选范围内相关性惩罚与优先跨域。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`types.go` |
| CAP-029 · Sticky 亲和 | **部分实现**：session TTL 及 eligible sticky 加分。 | 软负载阈值、熔断状态共同约束。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`sticky.go` |
| CAP-030 · 前缀键与有限记录 | **部分实现**：salted SHA256、TTL/上限，不存原文。 | scope/角色/tools规范化 HMAC。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`prefix_cache.go` |
| CAP-031 · 缓存 weak/strong 分级 | **目标待实现**：Hits 与最大 cached token 混合指数。 | 分别封顶，普通成功不得自强化。 | A-02 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`prefix_cache.go` |

## 探测与激活

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-032 · Router Judge 基本调用 | **部分实现**：可选分数与候选子集；显式无效置信度弃权，不按坏JSON子串猜选。 | margin/复杂度/风险/预算触发，固定schema和弃权。 | A-03 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`judge.go` |
| CAP-033 · Responses Judge 输入 | **本次修正**：Judge 使用 Responses 文本，不空读 messages。 | 协议特征与摘要统一。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`judge.go` |
| CAP-034 · Judge 选择不被二次规划覆盖 | **已实现**：CompileResolvedPlan 使用实际决策。 | 后续共用 planner 仍保证选择连续。 | A-01 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`planner.go` |
| CAP-035 · Semantic Top-M 索引与弃权 | **目标待实现**：没有完整在线语义证据路径。 | 归一化点积，0.65 max+0.35 mean，阈值/margin。 | A-03 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`planner.go` |
| CAP-036 · 多模型条件化激活 | **部分实现**：never/always/auto与复杂度阈值；auto先排除不兼容的流式/shim升级。 | ambiguity/risk/uncertainty/value/degradation+预算。 | A-03 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-037 · sample/budget_guarded | **目标待实现**：未实现完整五模式。 | 稳定HMAC采样，always也受硬预算约束。 | A-03 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |
| CAP-038 · 任务到 Flow Policy | **部分实现**：配置指定 MoA/MoV 路由。 | 基于证据的可配置选择，不写死复杂即MoA。 | A-03 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`router.go` |

## 流程

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-039 · Parallel synthesize | **部分实现**：多参考、allow_partial 与聚合备用可用。 | Quorum、多样性、wait_policy、final writer流式。 | A-04 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`moa.go` |
| CAP-040 · Parallel judge select | **部分实现**：选择原结果，失败默认首个可用。 | 匿名稳定打乱、rubric、低置信/二次Judge。 | A-05 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-041 · Best-of-N 一致性 | **部分实现**：固定N、确定性归一化多数，无多数汇总一次。 | n_min/n_max、自适应停止、更多 normalizer。 | A-05 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-042 · Propose critique revise | **部分实现**：单critic三步。 | 多critic issues、合并与失败显式处理。 | A-06 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-043 · Serial chain relay | **部分实现**：按Target去重的串行链。 | 独立stage ID、输入输出约束与失败策略。 | A-06 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-044 · Map-reduce specialists | **目标待实现**：当前只是 parallel synthesize 别名。 | 真实Planner、受限子任务与policy选择、唯一Reducer。 | A-04 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-045 · Verify then escalate | **部分实现**：二值验证，失败升级一次。 | 三态、fresh/improve、子计划与环限制。 | A-06 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-046 · Cascade budget | **部分实现**：顺序接受；本次修复重复primary。 | 累计金额/截止时间、每级接受与最后失败策略。 | A-07 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-047 · Dual path tool actor | **部分实现**：单Actor与通用旁路，Core不执行工具。 | 唯一工具所有者全流程、Observer协议、Actor流式。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |
| CAP-048 · Shadow evaluation | **部分实现**：background去重调用及运行统计。 | 标准摘要/Usage/Latency/Result ID与独立Evaluator。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`mov.go` |

## Race

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-049 · 四个公开 Race flow | **已实现**：四种旧flow及别名继续可调用。 | 继续保留；目标能力在下列行单列。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-050 · replicas/efforts 展开 | **已实现**：efforts覆盖replicas维度，固定且可重复。 | 新hedge模式仍应数清最大实际尝试。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-051 · 边界信号可配置 | **已实现**：start/step/tolerance，不能归因为降智原因。 | 版本化 Guard，仅作为观测风险信号。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-052 · fastest_acceptable取消 | **已实现**：首次可接受返回并取消其他本地尝试。 | 费用不假设取消即免费，补流式边界。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-053 · Acceptance/Selection分离 | **部分实现**：优先未退化成功；无可接受时可返退化200。 | 明确 Guard 三态与全拒绝策略。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-054 · hedged/judge-after-race | **目标待实现**：当前无这两种完整新flow。 | 延迟启动、可选Judge，均计上界和成本。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |
| CAP-055 · 工具/JSON/Stream Guard | **部分实现**：已检查Chat包络与基本function tool_calls；仍非完整JSON Schema/工具/流式Guard。 | 工具无文本、JSON schema与首事件检查。 | A-08 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`race.go` |

## 计划与预算

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-056 · plan零外部调用 | **已实现**：静态、无事件写入与Judge。 | 完整编译器继续满足。 | A-00 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`planner.go` |
| CAP-057 · preview有界证据探测 | **目标待实现**：当前等同静态plan。 | 只探测不答题，显式计探测预算。 | A-03 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`main.go` |
| CAP-058 · 当前计划解释范围 | **本次修正**：分项一致，bound_scope/estimate_basis显式。 | 实际全请求上界和关键路径不能仅靠标签。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`planner.go` |
| CAP-059 · 统一内部Typed Executor | **部分实现**：Direct/Auto（含动态部署节点）由计划执行器执行；MoV/MoA 仍显式函数并共用 Lease。 | 所有命名flow编译内部计划，不开放任意外部DAG。 | A-04 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`executor.go` |
| CAP-060 · 请求准入与有界等待 | **已实现**：全局并发、队列数与超时。 | 配置化多级有界队列与公平性。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-061 · 所有HTTP尝试共用Lease | **已实现**：含流式、Judge、旁路。 | 新增flow不得绕过。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`provider.go` |
| CAP-062 · 累计calls与并发分开 | **已实现**：Release不重置累计，背景保留同请求账本。 | 完整Envelope覆盖所有类别。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-063 · Account RPM/TPM | **已实现**：固定窗口、token预留/结算，apply不清零。 | 完整Retry-After与预算估算、未知用量处理。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-064 · 真实金额Reserve/Settle | **目标待实现**：没有货币预算账本。 | 明确币种/单位、取消失败也不默认为免费。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-065 · 关键路径/剩余deadline | **部分实现**：context与局部timeout。 | 编译上界含队列，保留final writer时间。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-066 · 累计中间空间上限 | **目标待实现**：单body大小有限，扇出合计未完整限额。 | 每请求总byte/token占用与截断/失败策略。 | A-07 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`moa.go` |
| CAP-067 · full/reduced/single variants | **目标待实现**：计划字段存在，不是完整裁减器。 | 编译显式变体，调度不删关键writer/verifier。 | A-07 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`planner.go` |
| CAP-068 · 半开单探针 | **目标待实现**：已能冷却后恢复，不限制为单探针。 | 恢复时并发唯一探测与容量调整。 | A-02 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`scheduler.go` |
| CAP-069 · 流式唯一writer | **部分实现**：Direct/Auto支持流与取消，MoV入口拒绝。 | 最终writer流式、首事件锁定、其他尝试取消。 | A-08 / [08_SCHEDULER_STANDARD](reference/v1-design/08_SCHEDULER_STANDARD.md)；`provider.go` |

## 运行与工具

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-070 · Strict decode各入口统一 | **已实现**：未知/重复/null/多文档等拒绝。 | 新schema保持同一解释。 | A-01 / [06_PRECOMPUTE_STANDARD](reference/v1-design/06_PRECOMPUTE_STANDARD.md)；`config.go` |
| CAP-071 · 请求固定RuntimeState | **已实现**：旧请求不混新配置，凭据固定到请求视图。 | 编译索引与观测快照继续一致。 | A-01 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`server.go` |
| CAP-072 · apply/rollback/重启恢复 | **已实现**：先保存再切换，冲突与同版本前驱处理。 | 后续编译元数据与版本一并恢复。 | A-01 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`server.go` |
| CAP-073 · Admin独立listener与CLI | **已实现**：Admin独立，runtime CLI实际操作运行实例。 | Panel调用相同接口，不另写一套公式。 | A-09 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`admin.go` |
| CAP-074 · 有界事件与drop计数 | **已实现**：sink不无限等待/积累。 | 新增事件同样有限。 | A-09 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`events.go` |
| CAP-075 · 完整标准评价记录 | **目标待实现**：尝试事件有局部关联，不是全量持久评价数据。 | Decision/Plan/Attempt/Evaluation与结果ID。 | A-09 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`events.go` |
| CAP-076 · 独立可选Panel | **目标待实现**：本次没有实现UI。 | 配置/样本/Prompt/版本管理，Core-alone完整可用。 | A-09 / [10_CORE_PANEL_CLI_EXTENSIONS](reference/v1-design/10_CORE_PANEL_CLI_EXTENSIONS.md)；`admin.go` |
| CAP-077 · 样本/Prompt/能力版本合约 | **部分实现**：配置Prompt和能力对象存在。 | 样本来源、版本、索引失效与评价绑定。 | A-09 / [09_RUNTIME_CONTRACTS](reference/v1-design/09_RUNTIME_CONTRACTS.md)；`types.go` |
| CAP-078 · 编译索引及失效矩阵 | **部分实现**：当前资源解析与运行视图。 | 路由索引/bitset/semantic/failure矩阵/变体完整预编译。 | A-01 / [06_PRECOMPUTE_STANDARD](reference/v1-design/06_PRECOMPUTE_STANDARD.md)；`config.go` |
| CAP-079 · 静态扩展边界 | **目标待实现**：尚无完整可选静态扩展注册体系。 | 不引入任意脚本；固定接口与Core独立运行。 | A-09 / [10_CORE_PANEL_CLI_EXTENSIONS](reference/v1-design/10_CORE_PANEL_CLI_EXTENSIONS.md)；`types.go` |

## 测试与交付

| ID / 能力 | 当前状态与行为 | 完整目标（不删减） | 下一任务 / 依据 |
|---|---|---|---|
| CAP-080 · 三组旧算法差分 | **本次修正**：每组1557记录，差异逐项解释。 | 新增算法继续可对照，不宣称等于真实质量。 | A-00 / [05_ALGORITHM_STANDARD](reference/v1-design/05_ALGORITHM_STANDARD.md)；`scripts/compare-legacy-algorithms.py` |
| CAP-081 · 原设计完整副本 | **本次修正**：33个文件逐字保留并记录摘要。 | 不缩减旧目标来满足当前代码。 | A-00 / [00_PRODUCT_NORTH_STAR](reference/v1-design/00_PRODUCT_NORTH_STAR.md)；`docs/design/reference/SOURCES.json` |
| CAP-082 · 16条可运行教学路由 | **本次修正**：配置/plan/本地HTTP均测试。 | 后续目标能力加真实断言，不能只看200。 | A-00 / [07_FLOW_CONTRACTS](reference/v1-design/07_FLOW_CONTRACTS.md)；`examples/design/config.mock.json` |
| CAP-083 · 真实质量/费用与平台实验 | **目标待实现**：本次无真实provider或生产实验。 | 配对holdout、全调用费用、目标平台与远端CI。 | A-09 / [00_PRODUCT_NORTH_STAR](reference/v1-design/00_PRODUCT_NORTH_STAR.md)；`docs/design/10_TESTING_AND_MEASUREMENTS.md` |

## 使用规则

详细代码路径与已有测试名称在 JSON 清单中。A-00 为本次交付；A-01～A-09 是继续开发任务，不因为本地测试通过就一起标成完成。新增一项旧能力差异时同时更新本表、对应章节、测试和任务状态；不能仅修改表中状态文字。
