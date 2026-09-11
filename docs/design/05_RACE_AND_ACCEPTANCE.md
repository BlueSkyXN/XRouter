# 05｜Race 与结果接受条件

[返回目录](README.md) · [当前专项说明](../DEGRADATION_GUARD_AND_RACE.md)

## 1. 先判断可用，再比较优劣

```text
Attempt results → Acceptance（可用/不可用及原因）
                           ↓
                    Selection（在可用集合排名）
                           ↓
              没有可用结果时执行明确失败策略
```

结果更长、token 更多、reasoning 计数避开某个数字，只是可观察信号，**不是正确性证明，也不是证明供应商降低模型能力的证据**。Race 可以改善某些失败或尾延迟情形，也可能增加费用和错误答案长度；必须通过真实对照任务评估。

## 2. 四个公开 flow 保留

| Flow | 当前展开与顺序 | 当前默认选择 | 适合解释的问题 |
|---|---|---|---|
| `parallel_race_max_output_v1` | 同题多个等价尝试并行，受并发限制 | max_output | 选择可见输出更充分的结果，不承诺质量最好。 |
| `boundary_guard_race_v1` | 多个尝试并行 | boundary_aware | 对配置的 reasoning 计数边界信号施加惩罚。 |
| `effort_ladder_race_v1` | target × efforts；未填 efforts 用 medium/high | boundary_aware | 比较不同 effort 的返回，不代表一定需要最高 effort。 |
| `serial_boundary_escalate_v1` | 先 primary，结果被信号判为退化再试替代序列 | 顺序接受 | 只在前一次不可接受时支付下一次成本。 |

别名仍由 `isSupportedMoVFlow` 接受，例如 race_max_output_v1、degradation_guard_race_v1、reasoning_effort_ladder_race_v1、boundary_guard_escalate_v1。新示例优先使用四个正式 ID。

当前所有这些 mov 入口仍要求非流式。不要因底层 provider 支持 SSE，就认为并行 Race 已能拼接多个上游流。

## 3. 尝试数怎么计算

`buildRacePlans` 优先 race.targets，否则按 candidates/references/target 去重，再缺省到 aggregator。当前通用 mov 配置检查仍要求 target/candidates/references/aggregator/fallbacks 至少一项，所以教学配置同时列出 candidates 与 race.targets；不能把仅含 race.targets 的片段当成完整可运行 route。

```text
显式 efforts 非空：attempts = distinct_targets × efforts_count
                   replicas 不再乘入；每个 effort 一次
没有 efforts：    attempts = distinct_targets × replicas
                   replicas<=0 时函数默认 2
```

effort-ladder 在展开前补默认 efforts。有效 parallelism 限制同时发出的数量，不把总调用数变小。例：两个目标、三个 efforts、replicas=4，当前展开 6 次，不是 24 次；两个目标、无 efforts、replicas=3 才是 6 次。

复制请求时保留原参数，单独复制 reasoning 对象后设置选定 effort，强制内部请求非流式；不就地修改共享原 body。不同协议对 effort 的映射受实际转换支持限制。

## 4. 当前评分的精确定义

从响应提取可见文本的近似 token 数 V、usage 输出 token O、usage reasoning token R、总 token T、时长 D（毫秒）。V 是近似长度，不是供应商真实账单；解析不到 usage 不应虚构账单数字。

```text
失败：score = -1,000,000 - index
成功：score = w_visible·V + w_output·O + w_reasoning·R
              + 按 selection 追加项
              - 可见长度不足惩罚
              - boundary 惩罚
              - incomplete 惩罚
              - w_latency·D
```

`w_visible<=0` 当前回退为 1。usage_total 再加 T；max_output/longest_output 再加 `3V`；fastest_acceptable 对接受结果加大的优先项，同时执行器支持首次可接受即返回并取消其余。boundary 默认惩罚 2500，incomplete 默认 5000，实际按 RaceConfig 覆盖。

标准比较型模式等待所有已安排尝试结束后选择；fastest_acceptable 是按完成顺序选首次成功且未退化的结果，不是等全部结果以后挑最小时长。取消只能要求本地停止等待/终止连接，不能保证服务商不再计算或不收费。

## 5. Reasoning Boundary：配置化风险信号

```text
boundary(k) = start + step·k, k>=0
默认 start=516，step=518
```

当前按非负 tolerance 判断 reasoning token 是否落在序列附近（低于有效起点或无正计数不命中），再按配置惩罚。该序列来自项目既有经验策略，不是这里重新验证的科学规律。没有供应商解释或标注实验，不能归因于降智、偷换模型或截断机制。

incomplete 可来自 finish/status 中的 incomplete、max_tokens、max_output_tokens、length 等信号；最小可见长度也是可配置阈值。纯工具调用可以没有可见文本，未来必须用 ToolCallValidityGuard，而不是因 V=0 一律拒绝。

## 6. 当前“无可接受结果”的行为不能隐藏

当前 selector 会优先挑可接受成功结果；没有时可能返回成功但被判为退化的结果；全部失败则返回失败结果。也就是说 `HTTP200` 不能单独证明达到 Race 接受条件。坏 JSON/缺字段的容错提取也不是完整 JSONValidityGuard。

2026-09-08 正确性修复后，`raceSucceeded` 要求合法 Chat completion 包络、非空 choices/message，以及文本、refusal 或基本合法的 function tool_calls。非 JSON 的200、空对象、缺失输出不再进入成功集合；若无合法结果且选中的是格式错误2xx，返回502。合法但退化的结果仍保留上面的既有策略；不会把它与协议损坏混为一谈。有效工具结果无文本不属于解析失败，但配置的最小可见长度仍是独立退化条件。此处不是完整 JSON Schema、工具参数 schema 或三态 Guard。

目标设计应强制明确三种情况：有可接受结果→正常选；只有退化成功→按 fail/return_degraded/显式替代；全部失败→保留适当上游失败原因，不虚构成功。选择原因、拒绝原因、尝试数和返回降级标记应能区分。

## 7. 完整 Race 原语保留

旧目标不止四个 wrapper。继续实现以下三种执行模式：parallel、hedged、serial_escalation。hedged 先发 primary，超过 hedge_delay 再发备用；在预算允许时用 first_acceptable 结束，其目标是降低无谓并行费用，而不是保证总是更快。

选择器保留 first_success、first_acceptable、best_score、judge_after_race；Judge 的调用和延迟独立计入上限。保留目标 flow `hedged_first_acceptable_v1`、`judge_after_race_v1`，但当前配置不会凭名字获得实现。

```text
必须具有的可组合 Guard
├── HTTPStatus / EmptyOutput / Incomplete
├── MinVisibleTokens / JSONValidity / ToolCallValidity
├── StreamFirstEvent
└── ReasoningBoundary / ProviderAnomaly
```

每个 Guard 返回 pass/fail/unknown 与 reason，不把“缺少 reasoning token 字段”当作明确未退化。强拒绝与软扣分由 profile 明确，不能把所有信号混成一个长度分数。

## 8. 上限、取消、流式和变体

parallel/hedged 上限是最多启动的尝试数加可选 Judge，不是并发数；serial 是所有可达阶段上限之和。每次实际 HTTP 必须先 Acquire；已经取消或超过截止时间不得再启动剩余尝试。选中后停止其余本地任务，确保 lease 和临时缓冲释放一次。

目标流式 Race 需要 StreamFirstEventGuard，在提交用户首事件之前决定 writer；一旦提交，禁止跨目标替换内容。未选流独立消费/取消，不能把多个上游 SSE 交错写入下游。当前不支持这条路径，不能为了宣布 streaming 完成只放开入口布尔检查。

预算不足可从 parallel 转为预先编译的 hedged/single 变体，但解释必须显示实际模式及接受要求变化；不能把需要 Judge 的流裁掉 Judge 后还报告同等选择含义。

## 9. 对照与待开发测试

已有 `race_test.go`、`review_execution_test.go` 覆盖展开、边界、序列升级、请求不变和取消等局部行为；第 10 章差分有 12 条历史展开样例，不代表所有 Race 组合都穷尽。

目标测试矩阵包括：首个成功但不接受、工具结果无文本、所有退化、缺 usage、坏 JSON、同时完成的稳定 tie、超时后不启动备用、选中时其他流释放、hedge 未到时不产生第二次费用、Judge-after-race 超预算降级。费用/延迟收益必须用相同真实任务和不同故障注入分别测量。任务 A-07/A-08。
