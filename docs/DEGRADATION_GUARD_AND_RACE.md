# XRouter Degradation Guard and Race Strategies

[Race 手册](design/05_RACE_AND_ACCEPTANCE.md) 保留历史公式、完整目标和旧版限制。当前流式入口与等待完整结果的选择策略分开处理。

## Streaming Race

`hedged_race_v1` 可以使用默认选择方式或 `race.selection: fastest_acceptable`。`parallel_race_max_output_v1` 及别名只有显式配置 `fastest_acceptable` 才能实时流式。Chat 使用 Chat SSE，Responses 只允许无状态输入和原生 Responses SSE。

首个候选需返回成功 HTTP 状态、SSE 媒体类型和一个完整有效的协议事件。响应头、注释心跳、失败事件和单独的结束标识不能获胜。选定后立即取消其他尝试，只有胜者写入下游。后续失败沿同一条流传递，不再切换目标。每个实际尝试都有自己的租约和调用记录，取消时缺失的用量保持未知。

需要先拿到完整答案的选择方式、最小可见长度、非默认边界或排名参数、显式 efforts、调试明细、Judge、串行监听、工具或结构化输出检查均要求 `stream=false`。无法在提交前满足这些要求时，计划与在线入口会在派发前拒绝。非流式的三态 Guard 和选胜公式保持原样。

## 1. 背景和边界

项目历史经验材料把 `reasoning_output_tokens` 在 `516 / 1034 / 1552 / ...` 附近的聚集作为一个可配置观察信号；本次没有重新开展真实 provider 实验来确认这一现象。XRouter 不能证明这是上游主动降质、截断或调度分层；XRouter 只能把它当成一种**可观测的风险信号**。

XRouter v5 的设计目标不是“破解上游”，而是做一个更鲁棒的路由层：

```text
当某次请求疑似落入低预算 / 固定边界 / incomplete / 过短输出时，
可以自动用并行或串行策略再跑一次或多次，
然后按可配置评分选择最终响应。
```

## 2. 边界公式

默认边界序列：

```latex
B_n = 516 + 518(n-1), \quad n \in \mathbb{N}^{+}
```

等价写法：

```latex
B = \{516, 1034, 1552, 2070, ...\}
```

边界命中函数：

```latex
hit(x) =
\begin{cases}
1, & x \ge b_0 - \epsilon \land \min(r, s-r) \le \epsilon \\
0, & otherwise
\end{cases}
```

其中：

```latex
r = (x - b_0) \bmod s
```

默认参数：

| 参数 | 默认值 | 含义 |
|---|---:|---|
| `boundary_start` | `516` | 第一个疑似边界 |
| `boundary_step` | `518` | 等差步长 |
| `boundary_tolerance` | `0` | 边界容忍区间 |
| `boundary_penalty` | `2500` | 命中边界后的评分惩罚 |

## 3. Race scoring

Race 不应只按“谁更长”选，因为最长输出不必然最好。XRouter v5 使用可配置综合分：

2026-09-08 正确性修复后，排名前先检查 Chat completion 的 JSON 包络、非空 choices/message 和实际文本、refusal 或合法 function tool_calls。HTTP 200 的乱码、空对象和缺失输出不能获胜；无合法结果且选中的是格式错误的 2xx 时返回 502。合法但命中退化信号的结果仍按旧策略处理，不把这项修复称为完整质量验证。主动取消的尝试仍可出现在执行记录中，但不再作为上游健康失败样本。

```latex
score_i =
  w_v V_i
+ w_o O_i
+ w_r R_i
- P_b \cdot I[boundary(R_i)]
- P_m \cdot I[incomplete_i]
- w_l L_i
```

含义：

| 符号 | 含义 |
|---|---|
| `V_i` | 可见输出近似 token 数 |
| `O_i` | 上游 usage 里的 output / completion token 数 |
| `R_i` | 上游 usage 里的 reasoning token 数，如果能拿到 |
| `L_i` | latency ms |
| `P_b` | boundary penalty |
| `P_m` | incomplete penalty |

OpenAI-compatible provider 不一定都返回 reasoning token 细节，所以 scorer 会按以下优先级读取：

```text
usage.completion_tokens_details.reasoning_tokens
usage.output_tokens_details.reasoning_tokens
usage.reasoning_output_tokens
token_count.reasoning_output_tokens
任意嵌套字段 reasoning_output_tokens
```

拿不到 reasoning token 时，XRouter 会退化为可见输出长度 + usage output token 评分。可见输出估算会按 Unicode 文本分段处理：CJK 字符按接近 1 字符/token 估算，其他文本继续使用空格词数和约 4 字符/token 的保守估算。

## 4. 策略一：parallel_race_max_output_v1

同一请求并行打多个 target 或同 target 多 replica，选择输出量最大的可用结果。

如果显式配置 `race.selection: "fastest_acceptable"`，XRouter 会在第一个成功且未被判定为 degraded 的结果返回时取消其他 in-flight attempts。`max_output` 和 `boundary_aware` 等需要比较输出量或边界分数的选择策略仍会等待全部 attempts 完成。

适用场景：

```text
非严格事实问答
代码生成 / 长文生成
希望规避偶发短输出
```

不适合：

```text
答案越短越好的任务
严格 JSON schema
强一致性任务
```

```mermaid
flowchart TD
    A[OpenAI-compatible request] --> B[Resolve model ID to xrouter/race/max-output]
    B --> C[Build race attempts]
    C --> D1[Attempt 1]
    C --> D2[Attempt 2]
    C --> D3[Attempt N]
    D1 --> E[Collect usage + visible output]
    D2 --> E
    D3 --> E
    E --> F[Score by max_output]
    F --> G[Return winner]
```

## 5. 策略二：boundary_guard_race_v1

并行请求多个候选模型或多 replica，但对命中 `516 + 518k` 的结果施加惩罚。

适用场景：

```text
疑似 reasoning budget 被分段
上游偶发短路
复杂 coding task
高 stakes patch / review
```

```mermaid
flowchart TD
    A[Request] --> B[Parallel race attempts]
    B --> C[Parse usage]
    C --> D{reasoning tokens hit boundary?}
    D -- yes --> E[Apply boundary penalty]
    D -- no --> F[No boundary penalty]
    E --> G[Score all attempts]
    F --> G
    G --> H[Pick highest non-degraded answer when possible]
```

## 6. 策略三：effort_ladder_race_v1

对同一 target 使用多种 reasoning effort 并行请求，例如 `medium/high/xhigh`，再用 boundary-aware scorer 选择结果。

```mermaid
flowchart LR
    A[Request] --> B[Clone body]
    B --> C1[reasoning.effort=medium]
    B --> C2[reasoning.effort=high]
    B --> C3[reasoning.effort=xhigh]
    C1 --> D[Scorer]
    C2 --> D
    C3 --> D
    D --> E[Winner]
```

注意：Chat Completions provider 未必接受 `reasoning` 字段；Responses API 对 reasoning workload 更合适。XRouter v5 保持 OpenAI-compatible 透传，不假设所有 provider 都支持该字段。

## 7. 策略四：serial_boundary_escalate_v1

先跑主模型；如果结果命中边界、incomplete、或输出低于最小 token 阈值，再串行升级到 fallback / aggregator。

```mermaid
flowchart TD
    A[Request] --> B[Primary target]
    B --> C[Parse usage + finish reason]
    C --> D{degraded?}
    D -- no --> E[Return primary]
    D -- yes --> F[Escalate target 1]
    F --> G{acceptable?}
    G -- yes --> H[Return escalation]
    G -- no --> I[Escalate next]
    I --> J[Select best among attempts]
```

适用场景：

```text
成本敏感
不希望每次都并行烧 token
只在异常时升级
```

## 8. 策略五：hedged_race_v1

先发主尝试，`hedge_threshold_ms` 默认 750 毫秒。流式和非流式备用都要等到阈值且有空闲并行槽位才能启动，即使主尝试提前返回可重试错误。路由 `parallelism`、服务并发和剩余调用预算同时生效。主尝试提前通过检查便直接返回，取消请求后停止派发。

```mermaid
sequenceDiagram
    participant U as User
    participant X as XRouter
    participant P as Primary
    participant H as Hedge
    U->>X: request
    X->>P: attempt primary
    alt primary acceptable before hedge_delay
        P-->>X: answer
        X-->>U: answer
    else threshold reached and capacity available
        X->>H: hedge attempt
        P-->>X: primary answer
        H-->>X: hedge answer
        X->>X: select best acceptable
        X-->>U: winner
    end
```

## 9. 策略六：judge_after_race_v1

先收集候选完整回答，再调用 Judge。Judge 失败或置信度不足时沿用 Race 排名。此策略不支持实时流式。

```mermaid
flowchart TD
    A[Request] --> B[Race attempts]
    B --> C[Top-K by boundary-aware score]
    C --> D[Judge model compares answers]
    D --> E[Return judge-selected winner]
```

## 10. 配置示例

```json
{
  "xrouter/race/boundary-guard": {
    "kind": "mov",
    "flow": "boundary_guard_race_v1",
    "candidates": ["openai-smart", "or-sonnet"],
    "parallelism": 2,
    "race": {
      "selection": "boundary_aware",
      "replicas": 1,
      "boundary_start": 516,
      "boundary_step": 518,
      "boundary_tolerance": 0,
      "boundary_penalty": 2500,
      "visible_weight": 1.0,
      "output_weight": 0.2,
      "reasoning_weight": 0.05,
      "include_debug": true
    }
  }
}
```

## 11. 响应元数据

成功响应中会追加：

```json
{
  "xrouter": {
    "race": {
      "strategy": "race",
      "selection": "boundary_aware",
      "winner_target": "openai-smart",
      "winner_score": 1234.5,
      "winner": {
        "visible_tokens": 800,
        "output_tokens": 1000,
        "reasoning_tokens": 900,
        "boundary_hit": false,
        "incomplete": false
      }
    }
  }
}
```

当 `include_debug=true` 时，还会包含每个 attempt 的摘要。
