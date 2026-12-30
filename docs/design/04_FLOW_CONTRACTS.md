# 04｜十类 MoV：用途、执行步骤与完整目标

[返回目录](README.md) · [原完整标准](reference/v1-design/07_FLOW_CONTRACTS.md)

## 0. 先区分三个层次

**MoA** 是“多个参考答案 + 一个综合模型”；**MoV** 是多模型协作的统称，不应把所有 flow 都实现成 MoA；**Race** 是多个尝试中的选择原语，另见第 5 章。

本章的逐项对照保留旧版执行路径与 v1 设计目标。新版 Flow 的参数、兼容性及失败处理见[现行策略](../STRATEGIES.md)和[协议边界](../OPENAI_COMPATIBILITY.md)。公开 `stages` 数组仍保留，配置中不能任意拼接执行节点。

### 共同约定

`Result Owner` 指决定最终结果的模型或选择器，不代表一定重新生成一次回答。返回选中候选时应保留其原始 completion、tool_calls、finish_reason 与 usage，而不是编造一个只有文本的新响应。

`C_core` 是以下公式描述的流程内逻辑调用数量；整请求的真实 HTTP 尝试上限还要计入重试、协议转换、Router Judge、listener、shadow。凡使用嵌套 policy/flow 的角色，调用数应替换成该子计划上限，不能一律按 1 计算。最外层调度始终约束实际调用。

流式支持取决于结果由谁写出。`parallel_synthesize_v2` 只让最终汇总模型写出，`dual_path_tool_acting_v2` 只让 Actor 写出。允许流式的 Race 在首个可提交事件后固定胜者。需要完整答案再评判的组合在派发前拒绝流式请求。具体限制见 `flow_stream.go`。

| Flow | 旧版结果负责人 | 旧版路径 | 相对原设计的差距 |
|---|---|---|---|
| parallel_synthesize | aggregator | 参考 + 汇总可运行 | 最低成功数、提前结束、多样性、仅汇总流式 |
| parallel_judge_select | 答案 Judge/默认首个可用 | 可运行 | 匿名稳定打乱、rubric、低置信策略 |
| best_of_n_self_consistency | 归一化多数/aggregator | 固定 N 一致性可运行 | n_min/n_max、分批提前停、更多 normalizer |
| propose_critique_revise | reviser | 单 critic 三步可运行 | 多维 critic、问题合并、显式失败策略 |
| serial_chain_relay | 最后目标 | 固定目标链可运行 | 独立 stage ID、输入输出约束、每步失败策略 |
| map_reduce_specialists | aggregator | **仍是 synthesize 别名实现** | 真正 Planner、受限子任务展开、专长策略选择 |
| verify_then_escalate | primary 或 escalation | 二值检查后升级 | pass/fail/abstain、嵌套计划、fresh/improve 模式 |
| cascade_budget | 首个可接受或最后结果 | 顺序尝试可运行 | 累计费用、每级接受条件、明确最终失败策略 |
| dual_path_tool_acting | actor | 单 actor + 通用旁路 | 完整 Observer 协议、工具会话约束、actor 流式 |
| shadow_evaluation | primary | 旁路调用及运行统计 | 标准评价记录、独立 evaluator、稳定采样 |

## 1. Parallel Synthesize：综合不同参考答案

```text
          ┌─ Reference A ─┐
Request ──┼─ Reference B ─┼─ Reducer ─ Final
          └─ Reference C ─┘
```

**用途**：同一问题需要多角度材料，再由唯一汇总者消除冲突。不是让三个模型投票，也不是拆成三个独立子任务。

**当前输入与步骤**：`references` 指定参考目标，缺省可用 candidates；`aggregator` 明确给出最清楚。收集阶段并发受 parallelism 限制，参考请求移除 tools/tool_choice/parallel_tool_calls，设 stream=false，添加 reference_prompt。取得参考文本后，用 synthesis_prompt 和低层级分隔参考内容交给 aggregator。aggregator 可按显式 fallbacks 重试。

当前 `allow_partial=false` 要求所有参考可用；true 至少一个可用。所有失败直接失败；每个参考只产生一次采样，不因后续汇总重新采样。当前会等待本批参考结束，没有“达到两个成功后立即汇总”的 quorum/wait_policy。

**完整目标**：references 有 minimum/maximum、多样性选择、`minimum_successes`、wait_policy；优先不同 model family、provider/failure domain、任务强项与低相关性组合。输出较多不等于意见独立。用最低成功数替代模糊的 allow_partial 时需迁移映射：false→全部，true→1 是兼容默认，用户可再提高门槛。

**上限**：`C_core = R_max + 1 reducer + optional final verifier + final fallback 上限`。最大并发为配置允许的参考并发，汇总阶段串行。目标可仅 reducer 流式；参考内容不提前混入用户输出。

**必须测试**：零成功、一成功与部分失败、quorum 达到但尚有慢参考、取消剩余任务、汇总失败后的备用、参考文本不变成配置指令、usage 不冒充只花了一次调用。对应已有 `review_execution_test.go` 与 `moa.go` 测试；quorum/多样性待任务 A-04。

## 2. Parallel Judge Select：选择完整答案，不重新综合

```text
Candidates A/B/C → 匿名候选表 → Answer Judge → 原始获选结果
                                         └→ 可选 polisher（目标）
```

**当前**：candidates 与 references 合并去重，分别生成答案。judge.target 优先，否则用 aggregator 作答案 Judge；没有有效 Judge 选择时返回配置顺序中的首个可用候选。当前候选名会出现在 Judge 输入中，未匿名，未稳定打乱。这里的 Answer Judge 与 Auto 的 Router Judge 是两个角色，前者看完整答案，后者选调用目标。

当前 flow 没有统一应用 `allow_partial=false`；它按可用候选处理，全部失败才失败。这不是整个项目 partial 策略已经一致的证明。

**完整目标**：按 request ID 稳定打乱匿名 ID，使用 rubric，输出 selection/confidence/reason_codes，只能选成功结果。低置信时明确配置“回基础排名首位 / 第二 Judge / polisher”；不能静默把异常当成高置信选择。select_raw 保留原响应，select_and_polish 由新 writer 产生新结果并计入成本。

**上限**：`C_core = candidates_max + judge + optional second_judge + optional polisher`；候选并发有限。默认不支持流式，因为评判前还不知道哪份结果被选。

**必须测试**：相同 request ID 匿名顺序稳定、未知/失败 candidate 不可选、Judge 超时与低置信分开、未选结果不被当成最终 usage、返回原 tool_calls 和 finish_reason。任务 A-05。

## 3. Best-of-N Self Consistency：可停止的一致性采样

```text
N_min samples → Normalize/Cluster → agreement
                                  ├─ 达阈值：选簇代表
                                  └─ 不足：下一批（最多 N_max）
                                            └─ 最终分歧：aggregate/escalate/fail
```

**当前**：显式 references 可包含重复 Target；未提供时使用一个目标按 parallelism 次数采样（函数默认 N=3，配置默认值可能先影响该字段）。采样会增加温度等多样性，不修改原 body。等所有样本完成后，对 JSON 做结构规范化，否则合并空白文本，按相同 key 分组。

`bestCount×2 > usable` 才是当前严格多数，分母是可用样本数，不是计划样本数；`allow_partial=false` 会在投票前拒绝不完整样本。JSON 数字用原数字表示处理，`1` 与 `1.0` 不保证归为同组；普通文本不做语义同义归并。多数返回该簇的一份原始结果；无多数时仅做一次汇总及其备用，不再次采样。

**完整目标**：n_min/n_max/batch_size、consensus threshold、normalizer exact/json/numeric/semantic/code，以及 disagreement action。短结构化答案优先确定性 normalizer；允许语义聚类时也必须定义阈值、额外调用数与不确定性。代码检查通过受控外部验证器，不让 Core 执行任意项目命令。

**上限**：`C_core = n_max + optional escalation/reducer`（加其备用/探测尝试）；并发=batch_size 与调度上限的较小值。达到一致阈值提前停；初始样本不足、所有格式错误、平票、预算不足要各有明确策略。

**必须测试**：2/3 多数、1/2 平票、JSON 键顺序、数值精度、失效样本分母、下一批启动与提前停止、无多数不二次采样。当前一致性不等于正确性，重复同模型也不等于独立证据。任务 A-05。

## 4. Propose / Critique / Revise：结构化批评后修订

```text
Proposer → Draft → Correctness/Completeness/Feasibility Critics
                           ↓
                      Issue Merger → Reviser → optional Verifier
```

**当前**：三个串行调用：proposer、一个 critic、reviser。critic 取候选/参考去重集合中的第二个；reviser 优先 aggregator。草稿失败返回失败；critic 失败仍会把提取到的内容交给 reviser，没有“批评成功但没有问题”和“批评调用失败”的完整区分。当前 reviser 并未自动追加 route fallbacks。

**完整目标**：多个 critic 按维度输出结构化 issues（dimension、severity、location、description、suggestion），必须达到 minimum_successes。确定性 issue merger 去重、排序和截断；模型 merger 是显式额外节点，不默默增加成本。Reviser 接收原请求、draft 和合并问题，不默认拼所有 critic 原文。

**失败策略**：proposer 失败按主路策略；critic 数不足可 fail_flow / 单模型替代 / 明示无批评修订；不能静默把失败当成空意见。被批评内容是数据，不应提升为系统指令。目标可仅 reviser 流式。

**上限**：`1 proposer + K_max critics + optional model_merger + 1 reviser + optional verifier`，另计各节点明确备用；并发主要为 critics。必须测试 critic 部分/全失败、重复问题合并、问题数量上限、reviser 获得原始问题、最终 writer 不被裁掉。任务 A-06。

## 5. Serial Chain Relay：固定阶段接力

```text
stage:draft → stage:review → stage:final
      输入/输出类型各自明确，不无界累积原文
```

**当前**：把 target、candidates、references、aggregator 组成去重 Target 链；每步看到原始请求及上一阶段文本，失败即停止。相同 Target 被去重，所以不能用当前 targets 列表表示“同一模型先起草再最终润色”两个独立阶段。

**完整目标**：以 stage ID 区分步骤，不以 Target ID 代替阶段身份。每步 target_or_policy、input_contract、output_contract、输出字节/token cap、失败 stop/skip/fallback/return_previous。只传约定输入，避免历史指数累积；只有最后阶段可流式。

**上限**：`stage_count + 每阶段备用尝试上限`，若 stage 本身是子计划则代入子计划界限；核心串行并发 1。必须测试重复 Target 不合并不同 stage、上下文模式、跳过失败后的输入、返回上一阶段是否保留结果身份。任务 A-06。当前禁止任意 stages 配置仍保持，完成阶段 compiler 后再开放受限 schema。

## 6. Map-Reduce Specialists：真正拆任务，而不是同题多答

```text
Planner → 结构化 subtasks（最多 S，深度 1）
                         ├→ allowed specialist policy A
                         ├→ allowed specialist policy B
                         └→ allowed specialist policy C
                                      ↓
                                   Reducer → Final
```

**当前事实**：`executeMoVChat` 遇到 `map_reduce_specialists_v1` 直接调用 `movParallelSynthesize`。配置里写这个名字，不会获得 planner、子任务拆分或专长路由；本次没有声称已实现这些功能。

**完整目标保持**：Planner 输出 `subtasks:[{id, goal, task_type, required_capabilities, max_output_tokens}]`，只能由允许的 specialist policies 解读执行。任务 ID 唯一，goal 非空，数量 ≤ max_subtasks，总输出有上限，max_depth=1；禁止递归展开，禁止 Planner 指定任意地址/凭据/不在范围内的模型。

每个 specialist 只拿到对应子任务和必要公共上下文，而不是复制整份大问题。Reducer 获得原问题、子任务定义、可用结果及失败标记；不得把缺失子任务的内容当成已经完成。可配置最低成功数/必做任务集合；Planner 格式失败选择停止或预先定义的单模型替代，不能任意猜拆分。

**上限**：`C_core = 1 planner + S_max specialists + 1 reducer + optional verifier`（specialist policy 有多调用时用子计划上界）。最大并发=min(S_max, configured_parallel)。只有 Reducer 是最终 writer。

**必须测试**：合法两任务确实分别收到不同 goal；超量、重复 ID、未知 policy、递归建议拒绝；Planner 超时；必需子任务失败；Reducer 仍保留；真实 HTTP 次数与展开图一致。任务 A-04 **必须改代码，而不是把文档改成“map-reduce 是并行汇总的一种叫法”**。

## 7. Verify Then Escalate：pass、fail、abstain 三分支

```text
Primary → Verifier ┬─ pass → 原 Primary
                   ├─ fail → Escalation
                   └─ abstain → 显式策略
```

**当前**：Primary 失败直接返回，并不自动升级；Verifier 缺省取候选集合中的第二个，缺失就直接返回 Primary。Verifier 返回 pass/passed/ok 等明确真值才通过；调用失败、解析失败或 false 都进入一次 escalation。当前只支持二值判定，升级输入会包含旧答案及 verifier 文本，route fallbacks 不会自动拼入升级目标。

**完整目标**：verdict=pass/fail/abstain、confidence、dimensions、issues。网络失败不算 pass，低置信应 abstain。Escalation 可是 Target、Smart Policy 或受限另一 flow，不能形成循环。context_mode 支持 fresh_retry（不传旧答案）和 improve_previous（传旧答案与 issues），避免固定锚定旧错误。

**上限**：`C_primary + C_verifier + C_escalation`；选择 pass 时只消耗前两者。预算不足时不可宣称“验证通过”，应按预定义策略返回/拒绝。普通模式验证前不能提交 Primary 的用户流；可提供显式跳过验证的 streaming variant，但解释中必须显示跳过。

**必须测试**：三态、低置信、无效 JSON、Primary 失败、Verifier 超时、fresh 不包含旧答、improve 带结构问题、升级路径环检测。任务 A-06。

## 8. Cascade Budget：按累计预算逐级升级

```text
Cheap → Acceptance → Mid → Acceptance → Strong → 最终策略
```

**当前**：按 target + candidates + fallbacks 顺序逐个请求，达到可观察接受条件就返回；条件包括调用成功、非 incomplete、可选最小可见长度、JSON 请求的文本可解析。当前各级拿原始请求，属于 fresh retry。耗尽全部阶段后返回最后结果，最后一个仍可能是不达接受条件的 200 响应。

本次去重完整级联序列，避免 `target` 同时出现在 candidates 时重复请求同一阶段；不会把 best-of-N 的有意重复采样去掉。

**完整目标**：各 stage 有 acceptance profile、context_mode、累计费用/调用/截止时间。事实、代码与推理默认 fresh，写作编辑可 improve。最后失败必须明确 return_degraded/fail/其他预定义替代，不能只因 HTTP200 就称成功。

**上限**：`Σ stage_plan.max_calls`，串行阶段间并发为各子计划并发最大值。无真实费用账本时不能称“保证预算内”。必须测试每步后预算扣减、重复目标序列、格式有效但答案差的边界、最终不接受、临近截止时间不再启动昂贵阶段。任务 A-07。

## 9. Dual-path Tool Acting：唯一工具调用负责人

```text
Actor → tool_calls / tool results / Final → Client 执行外部工具
    └→ Observer（只给评价，不产生被执行的 tool_call）
```

**当前**：固定 Actor 调用，成功后由通用 listener/shadow 机制观察；路由器不执行实际工具。没有完整 Observer 类型、统一工具会话约束及该 mov 入口下的 Actor 流式支持。

**完整目标**：只有 Actor 的 tool_call 可交给 Agent/Client 执行，Observer 的任何 tool_call 都只是不可执行的观察内容。posthoc 不阻塞主响应；observe_before_emit 可以检查但不得修改工具状态。工具轮次需保持唯一负责人、call ID 和 conversation 关联。

**上限**：Actor 计划上限与 Observer 上限分别计算；旁路也是实际成本，容量不足可跳过但不能偷偷变成第二个 Actor。必须测试同工具不双执行、Observer 失败不改主结果、工具会话多轮保持 actor、stream 首事件后不改 writer。任务 A-08。

## 10. Shadow Evaluation：旁路执行还要产生可用评价

```text
Primary → Emit
    └→ Background Shadow → 标准摘要/用量/时延/Result ID → optional Evaluator
```

**当前**：通用 shadow 路径去重目标、排除已选 primary，默认至多 4 个，独立约 20 秒上下文且保留请求调用账本。容量不足按 background 跳过，不改变主响应；目前主要是调用与运行统计，没有完整持久化评价数据集。

Serial listener 不是同一种东西：它会串行等待（单个默认约 15 秒），当前属于 essential work，可能增加主请求延迟；sample_rate 使用运行时随机数，不是目标版稳定散列采样。

**完整目标**：每个 Shadow Node/Target 至多一次，存标准化输出摘要、Usage、Latency、Result ID 与关联版本；Evaluator 独立策略和费用上限。前台 max_calls 若不包含旁路，也必须有 max_background_calls 和总费用上限，不能让旁路绕过账本。

**必须测试**：主响应完全一致、重复配置只调用一次、取消后的有限背景生命周期、队列满丢弃、不跨租户混样本、Evaluator 额外费用、稳定采样可重放。任务 A-08。

## 11. 计划裁减不得改变核心含义

保留旧目标 full、reduced、single_strong，可选 single_fast。裁减由 flow compiler 明确给出，而不是调度器临时删最后几个节点。

例如 synthesize 的 reduced 可以减少 references，但保留 reducer；PCR reduced 可减少 critic，但不能把 draft 冒充经过修订；map-reduce reduced 可减少非必需子任务或换成明确单模型替代，不能丢 reducer；Judge-select 如果去掉 Judge，必须标成不同 variant 并解释选择规则。

拓扑、result owner、partial/failure、Judge/verifier schema、streaming、上界或默认上下文模式变化，使用新 flow 版本或显式兼容策略，不只沿用 `_v1` 名字换掉语义。
