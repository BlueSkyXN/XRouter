# 03｜完整路由目标：保留旧标准并明确实现方法

[返回目录](README.md) · [当前实际算法](02_CURRENT_ROUTING.md)

**本章是后续必须达到的算法设计，不是当前 JSON 配置的能力说明。** 原依据为 [05 算法标准](reference/v1-design/05_ALGORITHM_STANDARD.md) 与 [06 预计算标准](reference/v1-design/06_PRECOMPUTE_STANDARD.md)。除兼容性澄清，原公式及目标不缩减。

## 1. 主结构：选什么模型，与从哪里调用，分开处理

```text
Request → AnalyzeOnce → Model 硬条件
                              │
             任务质量 / 能力余量 / 不确定性
                              │
                         逻辑 Model 排名
                              │
                 可行 Pool / Target 部署集合
                              │
         可靠性 / 本次费用 / 首字与总延迟 / 负载 / 亲和
                              │
       规则 + Semantic evidence + 可选 Router Judge
                              │
               固定排序 → 候选差距 → 多模型触发
                              │
                单模型计划 或 指定类型 flow
                              │
            预算选择 full/reduced/single_* 变体
                              │
       执行时同层部署调度 → 跨故障域 fallback
```

Model 不因账号一时 429 就被永久降为“质量差”；同一个模型的多个账号也不应在第一阶段被误当成多种独立模型增加其获选概率。Pool 约束不可被 fallback 或负载均衡悄悄绕过。

## 2. 一次分析产生不可变特征

协议特征必须区分 `requires_json_object` 与 `requires_json_schema`、文本/图像/工具、stateful Responses 与 native-required、stream、输入与输出 token 估计、消息数、调用者给的预算和 session。任务信号包括 code/reasoning/math/planning/writing/extraction/tool_use/long_context/risk，均是透明启发式或有来源的证据，不能自称成功概率。

目标复杂度为归一化 profile 权重的加权和并截到 [0,1]，而不是在代码里不断加无版本的关键词补丁。输出估算优先级为客户端显式 cap → route/policy 默认 → 任务经验值 → 全局默认；**估算不改写原请求生成参数**。估算值、来源、tokenizer 或近似方法必须进入解释。

## 3. 硬条件先于评分

Model 层检查 API、必要能力、上下文可容纳、输出上限、native Responses 必需性和候选范围。Target 层检查启用状态、协议、熔断、静态容量、请求禁用条件、硬费用上限及截止时间可行性。

失败必须返回具体原因，如 `context_window.insufficient`、`responses.native_required`、`breaker.open`、`budget.cost_ceiling`。不允许“能力不够但质量高所以获选”。工具或原生状态需求无法通过协议转换表达时，不通过删字段让请求勉强成功。

## 4. Model 评分

### 4.1 任务质量

```text
quality_fit(m) =
 (base_weight · quality.default + Σ signal(task) · quality.task)
 / (base_weight + Σ signal(task))
```

所有质量先验在 [0,1]，未设置某任务项时回退到 default；base_weight > 0。质量来源必须说明是人工先验、离线标注还是线上评估，不能把价格高直接当成质量高。

### 4.2 能力余量与不确定性

```text
context_headroom = clamp((context_window - estimated_input) / context_window, 0, 1)
model_uncertainty = prior_strength / (prior_strength + observed_quality_samples)
model_utility = w_quality·quality_fit + w_capability·capability_surplus
              + w_task_match·task_match - w_uncertainty·model_uncertainty
```

余量只作小权重辅助，不奖励无限大上下文。新模型没有质量观测时应标记不确定，而不是把质量设为零。这里的不确定性是样本不足量，不是模型内部概率或对某题的信心。

## 5. Deployment 评分

### 5.1 带先验的可靠性

```text
alpha0 = prior_strength × reliability_prior
beta0  = prior_strength × (1 - reliability_prior)
reliability = (alpha0 + successes) / (alpha0 + beta0 + successes + failures)
```

successes/failures 必须可归因。网络失败、超时、429、5xx、格式损坏、流中断、配置启用的不可接受结果可算部署失败；客户端格式错误、无效工具参数、本地配置错误等不能计入模型质量。

窗口或衰减、样本量、先验强度需要固定版本。慢请求、拒绝回答、内容质量差、账号额度用尽是不同观测，不合并为一个 failure 总数；质量评价与运行可靠性各有记录。

### 5.2 请求费用与单位

完整目标采用显式价率单位，计算本次预期输入/输出/缓存费用：

```text
expected_cost = uncached_input / unit_tokens × input_price
              + cached_input   / unit_tokens × cached_input_price
              + expected_output / unit_tokens × output_price
              + fixed_request_cost
cost_fit = exp(-expected_cost / cost_scale)
```

**当前 schema 的 `cost_in/cost_out` 是每 1K token，unit_tokens=1000；旧目标示例是每 1M token，unit_tokens=1,000,000。** 迁移时要显式标注/换算，不能仅更换除数。例：人为示例价率每 1K 输入 0.002、输出 0.006，预计输入 2000、输出 500，费用为 `2×0.002 + 0.5×0.006 = 0.007`；它不是任何真实模型报价。

未知价率应为 unknown 并使用明确保守策略，不当作免费。多次尝试、Judge、verifier、shadow 都计费；费用预算不能只算最后一次返回的 completion。

### 5.3 延迟、负载、亲和

非流式以平滑 total p95 为主，流式使用 TTFT p95 和 total p95 的 profile 权重组合，再加预计排队时间。先验与观测按样本量平滑：

```text
blended = (prior_strength·prior + samples·observed) / (prior_strength + samples)
latency_fit = exp(-latency_basis / latency_scale)
load_ratio = clamp(inflight / max_inflight, 0, 1.5)
load_penalty = min(load_ratio, 1)
```

延迟分位数需要可合并的统计实现和最低样本要求，不能把 EWMA 改名为 p95。并发无硬限额时必须明确定义分母策略，不能除零。Sticky 只在目标合格、未熔断且未超过软负载阈值时加分。

```text
deployment_utility = w_reliability·reliability + w_cost·cost_fit
                   + w_latency·latency_fit + w_cache·cache_affinity
                   + w_sticky·sticky - w_load·load_penalty
                   - w_uncertainty·deployment_uncertainty
```

## 6. Semantic Probe：只给证据，不直接下路由命令

样本向量在配置编译或数据准备时生成并归一化。首版内存精确扫描即可，不以“需要向量数据库”为前提。每个标签取 Top-M，默认 M=3，不超过该标签有效样本数。

```text
label_score = 0.65 × max_similarity + 0.35 × mean(top_m_similarity)
有效 = best_score >= match_threshold
    AND best_score - second_score >= confidence_margin
```

空输入、无索引、Embedding 失败、低相似度或标签差距不足都返回 `abstain`。只有一个标签时须用显式基准定义 margin，不能凭空把 second_score=0 当成高置信。输出应包含标签、分数、来源样本 ID、索引/Embedding 版本、是否弃权及原因。

Embedding 的实际外部调用必须计入探测预算；plan 不能为凑解释偷偷调用。样本构建与真实评估任务必须分离，避免用已见题证明路由优秀。语义证据的校正量要封顶，不能绕过能力条件。

## 7. Router Judge：有条件、有上限的再判断

```text
judge_required = top1_top2_margin <= margin_threshold
             AND (complexity >= threshold OR risk >= threshold OR task_value >= threshold)
             AND probe_budget_available
             AND mode != plan
```

输入包含经过限制的请求摘要、特征、合格候选及能力/费用/延迟级别，不包含账号凭据。输出使用固定 JSON Schema 的 ranked_candidates、confidence、reason_codes，不接受未知 ID。

```text
judge_adjustment = clamp(judge_score - neutral_score, -max_adjustment, +max_adjustment)
```

失败、低置信、格式不完整应弃权，而不是随机选择或把自然语言硬猜成指令。它不能改 Prompt、直接增加多模型数量、选择被硬条件排除的目标。当前 Judge 只作分数信号的能力保留，完整触发公式属于待实现项。

## 8. 最终排序与备用链

```text
final_score = model_utility + deployment_utility
            + rule_adjustment + semantic_adjustment + judge_adjustment
```

各修正量独立封顶。固定到六位精度后按 score 降序、reliability 降序、expected_cost 升序、expected_latency 升序、ID 字典序比较。当前稳定输入顺序与此不同，因此需独立算法版本与迁移测试。

备用排序应扣除 same provider/account/region/model family/failure domain 的相关性惩罚。可行范围内存在不同 failure domain 时第一备用优先跨域；没有时要明示相关性，不能假装具备容灾。不得因跨域而越过 Model/Pool/Route 的禁止范围。

可重试网络、超时、限流、5xx、坏上游内容和配置允许的不可接受输出可触发 fallback。普通不可重试 4xx、客户端错误不应扩大调用数。流式已经提交首个内容事件后，不允许换模型拼成同一条流。

## 9. 多模型激活与 Flow 选择

```text
ambiguity = 1 - clamp(top1_top2_margin / ambiguity_margin_scale, 0, 1)
activation = w_complexity·complexity + w_ambiguity·ambiguity
           + w_risk·risk + w_uncertainty·selected_uncertainty
           + w_task_value·task_value + w_degradation·degradation_prior
```

必须同时满足阈值、预算可行、协议兼容、route 允许与模式允许。保留五种模式：never、always、auto、sample、budget_guarded。`always` 也不能突破协议和硬预算；`sample` 用 route/session/request bucket 的带密钥稳定散列，避免同一会话随机跳转。

任务到 flow 是可配置 policy，不写死“代码必定 MoA”。例如结构化短结论适合一致性抽样，大任务拆分适合 map-reduce，失败可检测的低成本主路适合 verify→escalate。复杂度高并不自动说明并发回答一定更好；激活公式不称“恢复概率”。

## 10. 真正选择部署：最高可用优先层 + Weighted P2C

在已选 Model 的 Pool 内先做硬条件，再考虑健康且不过载的 sticky；随后选最高可用 priority tier，同层按 weight 取两个不同候选，比较：

```text
load_index = 0.50·inflight_ratio + 0.30·normalized_latency_p95
           + 0.20·attributable_error_rate
```

只有一个候选直接用它；权重无有效质量、候选重复、全熔断、额度耗尽都要有明确结果。随机源可从 request ID 派生以做本地重放；Acquire 仍需再次确认实时额度，不能把计划时的空闲当成执行时保证。

## 11. 缓存与版本

完整前缀键使用 HMAC-SHA256，规范化包含 scope、system/developer、工具 Schema、选定稳定消息和显式 hint。弱证据是普通成功/会话连续，强证据是供应商明确缓存读取 token；分别封顶。

```text
cache_affinity = recency × prefix_strength × evidence_confidence
               × max(cache_read_ratio, weak_assumed_ratio)
               × endpoint_match × target_cache_support
```

不让普通成功无限累积成“它总有缓存”的自我强化。TTL、上限、版本变更失效规则明确，不能把不同工具集或不同部署的记录混成一类。

特征、公式、语义聚合、Judge Schema、激活、fallback 相关性、部署选择器或 flow 失败语义变化必须升级算法版本；仅改参数仍要更新 runtime revision。当前 v3-compatible 路径作为对照，不能边试验边无标识替换全部流量。
