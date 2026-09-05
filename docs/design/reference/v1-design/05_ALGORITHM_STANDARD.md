# 05｜路由与算法标准 v1

- 文档状态：Normative Algorithm Specification
- 算法版本：`xrouter.algorithm/v1`
- 当前对照：`main@61db4db`

## 1. 目标

本标准将 XRouter 的路由行为固定为一条可解释、可预计算、可回归的流水线：

```text
Route Dispatch
→ Request Analyze
→ Hard Eligibility
→ Base Scoring
→ Optional Probes
→ Score Finalization
→ Multi-model Activation
→ Fallback Planning
→ Typed Plan Compilation
→ Scheduling
→ Deployment Selection
→ Execution
→ Evidence Update
```

任何实现优化都不得改变算法语义，除非提升算法版本。

## 2. 模式标准

```text
plan
├── 只执行静态计算
├── 不运行 Semantic Probe
├── 不运行 Router Judge
├── 不调用回答模型
└── 不更新状态

preview
├── 执行静态计算
├── 可运行 Semantic Probe
├── 可运行 Router Judge
├── 不调用回答模型
└── 不更新状态

execute
├── 执行全部允许步骤
├── 调用回答模型
└── 更新运行证据
```

## 3. Route Dispatch

标准优先级：

```text
1. System / Access Policy Constraint
2. Allowed Request Route Override
3. Exact Route Match
4. Longest Prefix Route Match
5. Explicit Public Direct Route
6. Default Route
7. Unknown Model Policy
```

v1 不要求通用正则路由。确有需求时作为后续版本，不与 Prefix 混用。

### 3.1 冲突规则

```text
Exact ID 冲突
└── 配置编译失败

相同 Prefix 冲突
└── 配置编译失败

多个 Prefix 同时匹配
└── 选择最长 Prefix

Route ID 与内部 Target ID 同名
└── 配置编译失败，避免隐式遮蔽
```

## 4. Request Analyze

每个请求只执行一次特征提取。

```text
Analyze Output
├── Protocol Features
├── Content Signals
├── Complexity
├── Risk / Task Value
├── Budget Hints
├── Session Key
└── Canonical Prefix Key
```

### 4.1 Protocol Features

```text
input_tokens_estimate
output_tokens_estimate
message_count
has_tools
tool_count
requires_tool_calls
has_vision
requires_json_object
requires_json_schema
stateful_responses
requires_native_responses
stream_requested
```

### 4.2 Content Signals

v1 标准信号：

```text
code
reasoning
math
planning
writing
extraction
tool_use
long_context
risk
```

信号范围为 `[0,1]`。

### 4.3 复杂度

v1 使用透明的加权模型，不直接输出“模型成功概率”。

```text
complexity = clamp(
    w_length       × length_signal
  + w_structure    × structured_output_signal
  + w_tools        × tool_signal
  + w_vision       × vision_signal
  + w_reasoning    × reasoning_signal
  + w_code         × code_signal
  + w_planning     × planning_signal
  + w_conversation × conversation_signal,
  0,
  1
)
```

权重由 Feature Profile 定义，编译时归一化。

### 4.4 输出 Token 估算

优先级：

```text
1. 请求显式 max_output_tokens / max_tokens
2. Route / Policy 默认输出预算
3. 任务类型经验值
4. 全局默认值
```

估算值只用于费用和 Plan 预算，不覆盖客户端原始生成参数。

## 5. Hard Eligibility

任何评分前必须执行硬过滤。

```text
Model Eligibility
├── API kind
├── capabilities
├── context_window
├── max_output_tokens
├── native Responses requirement
├── access policy
└── route candidate scope

Target Eligibility
├── Provider enabled
├── protocol support
├── circuit state
├── static capacity
├── hard cost ceiling
├── deadline feasibility
└── request-specific deny rules
```

硬过滤失败必须输出明确原因，例如：

```text
capability.tools_missing
context_window.insufficient
responses.native_required
provider.disabled
breaker.open
budget.cost_ceiling
```

## 6. Model Routing Score

第一阶段选择逻辑 Model 或 Model Pool。

### 6.1 Task-specific Quality Fit

```text
quality_fit(model) =
    (
      base_weight × quality.default
      + Σ signal(task) × quality.task
    )
    /
    (base_weight + Σ signal(task))
```

约束：

- 所有 quality prior 在 `[0,1]`；
- 未配置任务质量时回退到 `quality.default`；
- Capability 不满足时已经在 Hard Eligibility 中移除，不通过低分处理。

### 6.2 Capability Surplus

Hard Eligibility 只判断必须能力。Capability Surplus 可对“有利但非必需”的能力轻微加分，例如更大的上下文余量。

```text
context_headroom = clamp(
  (context_window - estimated_input_tokens) / context_window,
  0,
  1
)
```

该分项默认权重应较低，不能取代质量和费用。

### 6.3 Model Uncertainty

```text
model_uncertainty =
    prior_strength / (prior_strength + observed_quality_samples)
```

没有质量观测时不将模型判为低质量，而是对主流量增加有限不确定性惩罚。

### 6.4 Model Utility

```text
model_utility =
    w_quality     × quality_fit
  + w_capability  × capability_surplus
  + w_task_match  × task_match
  - w_uncertainty × model_uncertainty
```

费用和运行延迟可以使用该 Model 所有可用 Deployment 的最佳可行摘要作为弱信号，但动态部署选择在第二阶段完成。

## 7. Deployment Routing Score

第二阶段在已选 Model 的 Deployment Pool 中选择具体 Target。

### 7.1 Reliability Posterior

配置：

```text
reliability_prior ∈ (0,1)
prior_strength > 0
```

转换：

```text
alpha0 = prior_strength × reliability_prior
beta0  = prior_strength × (1 - reliability_prior)
```

在线可靠性：

```text
reliability =
    (alpha0 + attributable_successes)
    /
    (alpha0 + beta0 + attributable_successes + attributable_failures)
```

只计入可归因于 Target / Provider 的结果：

```text
计入失败
├── network error
├── timeout
├── 429
├── 5xx
├── malformed upstream response
├── premature stream termination
└── configured degradation failure

不计入
├── malformed client request
├── unsupported request field discovered before call
├── invalid client tool schema
├── access policy rejection
└── XRouter config error
```

### 7.2 Expected Cost

```text
expected_cost_usd =
    uncached_input_tokens / 1_000_000 × input_price
  + cached_input_tokens   / 1_000_000 × cached_input_price
  + expected_output_tokens / 1_000_000 × output_price
  + fixed_request_cost
```

```text
cost_fit = exp(-expected_cost_usd / cost_scale_usd)
```

`cost_scale_usd` 必须大于 0。

### 7.3 Latency Fit

非流式：

```text
latency_basis = blended_total_p95
```

流式：

```text
latency_basis =
    stream_ttft_weight × blended_ttft_p95
  + stream_total_weight × blended_total_p95
```

```text
latency_fit = exp(-latency_basis / latency_scale)
```

配置先验与观测值使用样本平滑：

```text
blended_latency =
    (prior_strength × prior_latency + samples × observed_latency)
    /
    (prior_strength + samples)
```

### 7.4 Load Penalty

```text
load_ratio = clamp(inflight / max_inflight, 0, 1.5)
load_penalty = min(load_ratio, 1)
```

超过硬并发上限时，Scheduler 不准入；Load Penalty 只用于硬上限前的软调度。

### 7.5 Sticky Affinity

```text
sticky_score = 1
```

仅当：

```text
session 绑定存在
AND target eligible
AND circuit closed
AND load_ratio <= soft_affinity_load_limit
```

否则为 0。

### 7.6 Cache Affinity

见第 11 节。

### 7.7 Deployment Utility

```text
deployment_utility =
    w_reliability × reliability
  + w_cost        × cost_fit
  + w_latency     × latency_fit
  + w_cache       × cache_affinity
  + w_sticky      × sticky_score
  - w_load        × load_penalty
  - w_uncertainty × deployment_uncertainty
```

## 8. Semantic Probe Standard

Semantic Probe 只产生证据，不直接选择 Model 或 Target。

### 8.1 样本向量

- 向量在配置编译或样本构建任务中生成；
- 所有向量预归一化为单位向量；
- 运行时余弦相似度等价于点积；
- 首版使用内存精确扫描，不引入向量数据库。

### 8.2 每标签分数

对每个标签取该标签 Top-M 匹配：

```text
label_score =
    0.65 × max_similarity
  + 0.35 × mean(top_m_similarity)
```

默认 `M=3`，但不能超过该标签有效样本数。

### 8.3 接受与 Abstain

语义证据有效必须同时满足：

```text
best_label_score >= match_threshold
AND
best_label_score - second_label_score >= confidence_margin
```

否则：

```text
abstain = true
```

Embedding 调用失败、样本索引不可用或输入为空也必须 Abstain，而不是猜测。

### 8.4 输出

```text
SemanticEvidence
├── labels
├── scores
├── best_label
├── margin
├── top_matches
├── embedding_profile_revision
└── abstain_reason
```

## 9. Router Judge Standard

### 9.1 触发条件

```text
judge_required =
    top1_top2_margin <= margin_threshold
    AND (
        complexity >= complexity_threshold
        OR risk >= risk_threshold
        OR task_value >= task_value_threshold
    )
    AND probe_budget_available
    AND mode != plan
```

### 9.2 输入

Judge 输入应包含：

```text
├── 请求摘要或受控文本
├── Request Features
├── Eligible Candidate IDs
├── Candidate Capability Summary
├── Estimated Cost / Latency Class
└── 固定 JSON Schema
```

不得包含 Provider Credential 或未脱敏控制字段。

### 9.3 输出

```json
{
  "ranked_candidates": [
    {"id": "model-a", "score": 0.82}
  ],
  "confidence": 0.78,
  "reason_codes": ["code_quality"]
}
```

### 9.4 有界修正

```text
judge_adjustment(candidate) =
    clamp(
      judge_score(candidate) - neutral_score,
      -max_adjustment,
      +max_adjustment
    )
```

Judge 不得：

- 选择 Hard Eligibility 外的候选；
- 改写用户 Prompt；
- 直接决定多模型调用数；
- 在 `plan` 模式运行。

## 10. Final Candidate Score

```text
final_score =
    model_utility
  + deployment_utility
  + rule_adjustment
  + semantic_adjustment
  + judge_adjustment
```

所有 Adjustment 必须有独立上限，不能绕过 Hard Eligibility。

### 10.1 确定性排序

```text
1. final_score 降序
2. reliability 降序
3. expected_cost 升序
4. expected_latency 升序
5. candidate ID 字典序
```

浮点比较使用固定精度，例如保留 6 位小数后比较，避免不同平台极小误差改变顺序。

## 11. Prefix Cache Affinity Standard

### 11.1 Key

```text
prefix_key = HMAC-SHA256(
    deployment_secret,
    access_scope
    + canonical_system_messages
    + canonical_developer_messages
    + canonical_tool_schemas
    + selected_stable_prefix_messages
    + explicit_cache_hint
)
```

默认不保存原始 Prefix。

### 11.2 Evidence Level

```text
none
└── 没有亲和证据

weak
├── session 连续性
└── 普通成功，但无 cached_tokens

strong
└── Provider 明确返回 cache_read_input_tokens > 0
```

### 11.3 分数

```text
recency = exp(-age_seconds / tau_seconds)

prefix_strength = clamp(
  prefix_tokens / full_strength_tokens,
  0,
  1
)

cache_read_ratio = clamp(
  cache_read_tokens / max(input_tokens, 1),
  0,
  1
)

cache_affinity =
    recency
  × prefix_strength
  × evidence_confidence
  × max(cache_read_ratio, weak_assumed_ratio)
  × endpoint_match
  × target_cache_support
```

限制：

```text
weak evidence score <= weak_score_cap
strong evidence score <= strong_score_cap
```

普通成功不得无上限增加 Hits 并形成自强化。

## 12. Fallback Planning Standard

Fallback 不仅按分数排序，还需考虑故障相关性。

```text
fallback_score =
    final_score
  - same_provider_penalty
  - same_account_penalty
  - same_region_penalty
  - same_model_family_penalty
  - same_failure_domain_penalty
```

如果存在不同 Failure Domain 的可行候选，第一备用目标应优先跨域。

Fallback 只在以下情况运行：

```text
network
timeout
rate_limit
upstream_5xx
malformed_upstream
configured_unacceptable_output
```

客户端错误和不可重试 Provider 4xx 默认不继续。

## 13. Multi-model Activation Standard v1

v1 不使用未经数据校准的“恢复概率”模型，而使用透明的激活分数。

```text
ambiguity = 1 - clamp(
  top1_top2_margin / ambiguity_margin_scale,
  0,
  1
)

activation_score =
    w_complexity  × complexity
  + w_ambiguity   × ambiguity
  + w_risk        × risk
  + w_uncertainty × selected_uncertainty
  + w_task_value  × task_value
  + w_degradation × degradation_prior
```

激活必须同时满足：

```text
activation_score >= threshold
AND flow_budget_feasible
AND flow_protocol_compatible
AND mode allows multi-model
AND route policy allows flow
```

标准模式：

```text
never
always
auto
sample
budget_guarded
```

`sample` 必须使用稳定 Hash 采样，避免同一 Session 随机跳变：

```text
sample_key = HMAC(route_id + session_id + request_bucket)
```

## 14. Flow Selection Standard

任务到 Flow 的默认映射仅作为 Policy，不写死在代码：

```text
多观点综合                → parallel_synthesize
完整答案择优              → parallel_judge_select
短结构化结论              → best_of_n_self_consistency
高价值方案和文档          → propose_critique_revise
明确阶段接力              → serial_chain_relay
可拆分大型任务            → map_reduce_specialists
低成本主路、失败升级       → verify_then_escalate
成本阶梯                  → cascade_budget
唯一 Tool-call Owner      → dual_path_tool_acting
新模型旁路评测            → shadow_evaluation
异常输出与尾延迟          → race family
```

## 15. Deployment Selection Standard

在已选 Model 的 Target Pool 中：

```text
1. Hard Eligibility
2. Healthy Sticky Target，若负载未超过软上限
3. 选择最高可用 Priority Tier
4. 同层 Weighted Power-of-Two Choices
5. 失败后优先跨 Failure Domain
```

### 15.1 Weighted Power-of-Two

- 按权重随机抽取两个候选；
- 若仅有一个候选则直接选；
- 选择 Load Index 更低者。

```text
load_index =
    0.50 × inflight_ratio
  + 0.30 × normalized_latency_p95
  + 0.20 × attributable_error_rate
```

随机种子必须可从 Request ID 派生，便于测试重放；生产中不要求跨进程完全一致。

## 16. Explain Standard

每次 `plan`、`preview` 和按需 `execute` 必须能够输出：

```text
├── matched_route
├── runtime_revision
├── features
├── eligibility results
├── score components
├── probes planned/executed
├── selected model/pool/target
├── fallback chain
├── activation result
├── selected flow
├── plan bounds
├── plan variant
└── reason codes
```

不得在 Explain 中返回原始 Credential 或完整敏感 Prompt。

## 17. 算法版本规则

下列任一变化必须提升算法版本：

```text
├── Route Dispatch 顺序
├── Feature 定义
├── 评分公式
├── Semantic 聚合公式
├── Judge Schema
├── Activation 公式
├── Fallback 相关性规则
├── Deployment Selector
└── Flow 失败语义
```

只修改默认参数，可以保留算法版本，但必须提升 Runtime Revision。
