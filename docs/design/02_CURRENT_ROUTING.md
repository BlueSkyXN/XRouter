# 02｜当前真正执行的路由算法

[返回目录](README.md) · [完整目标](03_TARGET_ROUTING.md)

本章描述当前代码，不把目标公式冒充正在运行的算法。实现依据：`router.go`、`two_stage.go`（特征/选模/部署评分）、`two_stage_execute.go`（计划编译与实际派发）、`executor.go`、`routing_profile.go`、`judge.go`、`prefix_cache.go`、`metrics.go`、`sticky.go`；新版行为测试集中在 `two_stage_test.go`，旧公式保真基线在 `legacy_routing_test.go` 与 `algorithm_parity_test.go`。

## 1. 入口匹配：先确定策略，再讨论评分

```text
允许的请求 target/targets 直连覆盖
                  ↓ 没有覆盖
exact route → 最长 prefix（match_prefixes 与 route 名末尾 * 一起比较）
                  ↓ 未命中
已配置 Target → default route → unknown_model_policy
```

同长度匹配使用确定顺序；不是先扫一遍 prefix，失败后才考虑 wildcard。显式禁用的 Target 不会变成未知模型透传。未知模型只按配置的 `reject`、`passthrough_openai` 或 `passthrough_openrouter` 处理，不根据名字中有没有 `/` 猜服务商。

`direct_alias` 只改变目标/模型映射并去掉 XRouter 私有字段，不使用 Auto 的分数改选目标，也不擅自改写用户 messages、tools、tool choice 或生成参数。原生协议直转与有限 shim 的转换边界见第 7 章。

## 2. Auto 的实际顺序（two_stage_v1）

2026-09-12 起，Auto 路由必须声明 `algorithm: two_stage_v1`；旧 Target-relative 评分不再是生产路径。

```text
请求特征（一次分析）→ 多模型触发检查
              ├── 触发：生成 MoA/MoV 决策，走对应 flow
              └── 不触发：two_stage_v1 两阶段处理
                           ↓
     硬资格筛选（协议/能力/context/output/required keyword/Pool 范围）
                           ↓
     按 Model 分组（账号副本折叠为一票）→ Model 评分排序
                           ↓
     读取 sticky / prefix / metrics / 可选 Judge（Model ID 维度）
                           ↓
     compileTwoStagePlan：逻辑 Model 节点 + 获准 CandidateTargets
                           ↓
     执行期刷新观测 → 最高可用 priority 层 → Weighted P2C → 原子租约
                           ↓
     租约拒绝同范围重选；retryable 失败进入下一 Model；非 retryable 停止
```

旧公式描述（第 5 章保留部分）与旧规划移入 `legacy_routing_test.go`，仅作为差分基线编译到测试二进制；差分脚本 `scripts/compare-legacy-algorithms.py` 继续校验历史公式保真，不构成新旧 selector 等价证明。新增部署选择语义：满载/本地租约拒绝在节点获准范围内重选未试部署，不计为上游失败；真实 retryable 失败按计划进入下一逻辑 Model；一旦流式响应提交，writer 固定。Responses 请求对 Smart 决策只执行一份计划，协议（原生或受限 shim）由实际部署决定。

当前多模型检查早于完整候选排名，不具备目标设计中根据 top1/top2 差距计算 ambiguity 的完整逻辑。当前激活配置主要是 `never / always / auto` 与复杂度阈值；完整的 `sample / budget_guarded` 不能靠在 JSON 里填入名字就获得。

2026-09-08 修复：`multi_model=auto` 先确认请求可用于当前多模型协议；流式请求、带原生状态或无法转换成 Chat 的 Responses 不自动升级，继续选择兼容单模型。显式 always/MoA/MoV 仍保留协议错误，不偷偷将 stream 改成 false。这是激活的可行性修复，不是完整预算/ambiguity 激活算法。

候选为空时按全部 Target ID 的字典序枚举；显式 candidates 保持其配置顺序并去重。显式 fallback 只作为尾部替代项，不计入候选评分及成本/延迟归一化范围。普通候选都被能力条件排除但存在合格 fallback 时，实际路由仍可选择 fallback。

## 3. 特征提取

`analyzeRequest` 对 Chat 的 messages 文本及 Responses 的 instructions/input 取内容，递归读取嵌套文本。文本长度按 Unicode 字符计数，不按 UTF-8 字节数。

```text
complexity = clamp01(
    min(0.45, rune_count(text) / 8000)
  + 0.06 × 命中的不同 marker 数
  + 0.12 × NeedsTools
  + 0.08 × NeedsJSON
  + 0.15 × NeedsVision
)
```

marker 列表（同一个词重复出现只算一次）：

````text
```、prove、derive、architecture、debug、refactor、security、benchmark、
math、sql、rust、golang、kubernetes、distributed、并发、架构、推理、证明、代码
````

上面第一项是三个反引号，即代码围栏标记。它是启发式文本命中，不是语义分类器；例如普通文字出现 `sql` 也会增加复杂度。

| 特征 | 当前识别 | 不应推断 |
|---|---|---|
| NeedsTools | 非空 tools，或明确要求工具的 tool_choice。 | 不等于路由器自己执行工具。 |
| NeedsJSON | Chat response_format 或 Responses text.format 的 type 包含 json。 | 不等于验证了完整 JSON Schema。 |
| NeedsVision | 内容结构中的 image_url/input_image。 | 普通文本提到 image 不算图像输入。 |
| MaxTokens | Chat 优先 max_completion_tokens 再 max_tokens；Responses 用 max_output_tokens。 | 不自动覆盖客户端参数，也不等于模型实际会输出这些 token。 |
| TaskLabels/Keywords/NeedsReasoning | 规划说明中保留。 | 不能据此声称完整任务向量或 reasoning 硬条件已参与在线选择。 |

本次让静态规划复用这一套特征函数，修复先前两套复杂度、图像和 JSON 判定不一致的问题；这还不等于整个请求生命周期已经保证只调用特征提取一次。

## 4. 当前硬条件

实际 Auto 已检查 Target 能否使用所需 API（Responses 可走合适的 Chat shim）、tools/json/vision 能力及 required 关键词规则。配置解码/资源解析还负责账号启用状态和有效引用。

2026-09-08 修复后，Auto 与静态规划共用正值 `context_window` / `max_output_tokens` 筛选；输入估算为消息、instructions/input、工具与输出格式等字段序列化后的 UTF-8 字节数，再加客户端显式输出 cap 检查上下文。零值表示未提供限制；不覆写客户端生成参数。该估算偏保守，可能排除精确 tokenizer 下仍可容纳的请求，也不能完整计算图像/音频 token、上游额外模板或 Responses 已存历史，因此不是精确上下文保证。静态特征给出估算值及依据，排除原因使用 `context_window.insufficient` / `max_output_tokens.insufficient`。Auto fallback 同样检查。

流式 Responses 和 previous_response_id/conversation 要求原生候选。完整的 native-required 分类、实际费用上限、关键路径截止时间等统一可行性筛选仍未完成。坏的或禁用的配置引用可能在策略实体化阶段直接报错，而不是被解释成一个可忽略候选。

关键词规则是：`Any` 为空或至少一个命中，**并且** `All` 全部命中。命中规则后按 Targets 或 Tags 匹配候选。`require=true` 将选择范围变成硬条件；普通规则贡献 `boost - penalty`，其中 `boost=0` 会用旧默认值 `0.05`，不是禁用规则。

## 5. 评分公式

### 5.1 two_stage_v1 当前评分（生产路径）

Model 层：`model_utility = w_quality·quality_fit + w_capability·context_headroom + w_task_match·task_match − w_uncertainty·model_uncertainty`，其中 quality_fit 由 Model 的任务质量先验与请求任务信号按 `prior_strength` 平滑合成。Deployment 层：`deployment_utility = w_reliability·reliability + w_cost·exp(−expected_cost/cost_scale) + w_latency·exp(−latency/latency_scale_ms) + w_cache·cache + w_sticky·sticky − w_load·load − w_uncertainty·deployment_uncertainty`。总分六位量化，tie-break 依次比较可靠性、已知费用、延迟与 Model ID。权重与尺度来自 `routing_profiles`（`version: two_stage_v1`）或 objective 预设；价率量级基准见 [03_TARGET_ROUTING §5.2](03_TARGET_ROUTING.md)。计划/执行解释边界保持 `bound_scope=core_strategy_only` 与"非请求预算"标注。

### 5.2 已退役的旧公式（差分基线）

令 `Q=clamp01(quality)`，`R=clamp01(reliability)`，`K` 为能力适配分，`A` 为实际前缀证据分，`J` 为 Judge 分，`S` 为是否命中 sticky。

```text
cost_rate = cost_in + cost_out
C = 1 - min(1, cost_rate / max_candidate_cost_rate)
L = 1 - min(1, latency_ms / max_candidate_latency_ms)

score = wQ·Q + wC·C + wL·L + wR·R + wK·K + wA·A + wJ·J
      + wS·S
      + 0.12·complexity·Q
      + keyword_adjustment
      + health_adjustment
```

分母最大值不大于零时取 1。`cost_rate` 不是某一次请求账单；当前 `cost_in/cost_out` 是每 1K token 的价率，输入输出简单相加只是旧排序指标。

| objective | Q | C | L | R | K | A | S | J | 合计 |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| balanced | .30 | .18 | .14 | .16 | .10 | .08 | .02 | .02 | 1.00 |
| quality | .48 | .06 | .06 | .18 | .12 | .04 | .02 | .04 | 1.00 |
| cost | .16 | .42 | .12 | .12 | .08 | .06 | .02 | .02 | 1.00 |
| latency | .18 | .10 | .40 | .14 | .08 | .06 | .02 | .02 | 1.10 |

权重表必须以 `defaultSmartWeights`（`types.go`） 的实际值为准；旧版允许自定义非归一化权重，不会自动把它们缩放到和为 1。**分数不是概率，也不保证位于 [0,1]。** 默认 latency 的权重和与其他档位不同，不在本次兼容性修正中悄悄“纠正”；未来归一化算法须另立版本。

同分使用稳定排序：显式 candidates 的先后顺序会影响同分胜者，隐式枚举则按字典序。目标版“固定六位精度 + 可靠性/费用/延迟/ID”次序还没有切换。

以下小节描述 2026-09-12 之前的生产公式。它已从生产移除、仅保留在测试基线中，不再接受 `score_normalization` 配置；保留原文仅供历史差分对照。2026-09-08 曾新增 `score_normalization.version=fixed_scale_v1`，必须同时给出正数 `cost_scale` 与 `latency_scale_ms`，仅将 C/L 改为：

```text
C = exp(-(cost_in + cost_out) / cost_scale)
L = exp(-latency_ms / latency_scale_ms)
```

健康延迟修正也使用这个固定 latency scale，避免加入一个更慢、更贵且质量更差的无关候选就改变既有分数。价率仍是旧单位的相对指标，不是本次请求费用；关键词、Judge、观测本身改变仍可能合理地改变排名。省略该配置或选择 `candidate_max_v3` 保持上文旧公式，旧版候选相关性也随之保留；不自动迁移现有配置。参数示例与回退方法见 [配置说明](../CONFIGURATION.md#score-normalization-and-compatibility)。

请求级 objective 修复为明确选择相应完整预设权重；不传覆盖时保留路由自定义权重。该行为不依赖 defaults 是否已把旧权重写入配置，也不绕过 `request_overrides.enabled`。

## 6. 运行状态修正与故障判定

`MetricsStore.TargetScoreAdjustment` 使用成功率 EWMA 和延迟 EWMA，更新系数为 `0.25`。

```text
health_adjustment = (success_ewma - 0.95) × 0.25
                  - 0.08 × clamp01(latency_ewma / max_candidate_latency)
```

记录显示熔断时间尚未结束时，评分修正为 `-1000`。连续三次可重试失败可触发 30 秒冷却。在线发送前还有部署健康检查，不能仅看一个评分公式就认为“低分但仍可调用”。

2026-09-11 的运行边界修复将目标评分观测绑定到请求固定的 RuntimeState：endpoint、解析后凭据、请求 headers/协议支持、账号、逻辑/上游模型、目标 protocol 或 extra_body 变化时使用新观测；相同调用身份的目标继续共享有界观测，旧请求晚返回不会污染新身份。累计监控计数不清零，价格/质量先验或路由权重变化也不清空健康样本。此修复不改变 v3 / fixed_scale_v1 公式，不新增配置迁移。对应 `Metrics.forRuntime` 与 `TestRuntimeBoundaryHealthIdentity` / `TestRuntimeBoundaryLateHealthResults`。

身份比较复用执行链的 `targetByName`，也覆盖不在静态 Target 表中的 passthrough：策略切换或 priority/weight 调整导致实际 provider/account 改变时隔离旧观测；实际账号不变时继续保留。首次在途调用会先登记有界观测槽，覆盖流式及非流式请求在刷新后才返回首个结果的情况。对应 `TestRuntimeBoundaryPassthroughHealthIdentity` 与 `TestRuntimeBoundaryLatePassthroughHealth`。

当前 EWMA 与目标版带先验的 Beta 可靠性后验不同，也没有完成全部客户端错误/供应商错误归因。目标不能删，但不可把这个修正量称为已校准的成功概率。

2026-09-08 修复将健康样本与执行计数分开：只有实际尝试的上游成功、可重试失败或网络/超时错误参与健康；本地准入/容量拒绝、主动取消和普通不可重试客户端4xx不参与。流式、Race、参考、Judge和旁路共用判定，不能仅凭执行 error 计数断言目标不健康。

## 7. 前缀亲和：当前是关联记录，不是响应缓存

当前 `PrefixKey`：先取显式 cache hint 或请求文本的前 N 个 Unicode 字符，再计算：

```text
SHA256(hash_salt + "\0" + prefix)
```

当前并不是把角色、工具 Schema、调用范围等规范化后执行 HMAC 的目标设计。记录只存 hash、次数、最近时间、cached token 等，不存原文；同样不意味着不同调用范围已经完成隔离。

```text
recency = 0.5 ^ (age_seconds / half_life_seconds)  # 默认半衰期 1800 秒
strength = min(1, Hits / 4)
cached = min(1, CachedTokens / 4096)
support = target.cache_support_score（未给出正值时为 0.5，给出正值时截到 [0,1]）
affinity = clamp01((0.55·recency + 0.25·strength + 0.20·cached) × support)
```

Hits 是观察次数，普通成功不证明供应商缓存命中；CachedTokens 保存过往较大观测而非本次预计命中比例。完整目标的 weak/strong 分级与分别封顶尚未落地。旧公开说明中写成连乘公式，现已改成当前真实公式并将连乘方案放入目标章。

## 8. 路由 Judge 与静态说明

Judge 不是最终答题模型，只返回候选的目标/分数等信息。`judge.candidates` 是可加 Judge 分的子集，其余合格候选不会因此被删除。超时/失败/无有效解析时保留普通路由，不把不存在的候选写回。

2026-09-08 修复：显式 confidence=0/null/负数/大于1均弃权，连同 scores 丢弃；只有完全缺省 confidence 才沿用旧 0.75 默认加分。坏 JSON 不再按候选名子串猜选择，裸的精确候选名仍作兼容输入。完整置信度校准、低 margin 触发和任务画像仍未实现。

本次修复 `buildJudgeRouterBody` 对 Responses 错用 Chat 文本提取而丢失 input 的问题。静态 `plan` 和当前 `preview` 都不调用 Judge；现有请求 `dry_run` 也不调用 Judge，但可能读取当前 sticky/cache/metrics，因此不一定与“空观测快照”的 StaticPlan 相同。

静态输出增加以下明确标识：

```json
{
  "observations": "empty_static_snapshot",
  "bound_scope": "core_strategy_only",
  "estimate_basis": "est_cost=sum_target_price_rates; est_latency=max_target_latency_ms; neither_is_a_request_budget"
}
```

StaticPlan 的 Auto 分数与无动态证据的在线公式一致；在线有 Judge、缓存、sticky 或健康信息时改变结果是预期行为。不要把静态计划当作刚刚一次执行的逐步重放。

## 9. 当前解释数值的边界

`max_calls` 是核心策略节点规模，未合并所有 router Judge、listener、shadow、native→shim 重试。`est_cost` 是价率相加，`est_latency` 是目标先验最大值；串行三步显然不能用最大单步延迟表示总时长。字段为兼容而保留，已显式标出含义。

这些边界不是降低旧版预算要求；完整请求预算、真实调用次数和关键路径估算继续列入 [运行与预算](06_RUNTIME_AND_BUDGETS.md) 及实施任务。静态数值的误解不能通过改一行标签后宣布解决。
