# XRouter Strategies

For step-by-step current behavior, full target contracts and known gaps, see the [algorithm handbook](design/README.md). Flow names are retained, but not every target-design feature is implemented.

## Strategy families

| Kind | Primary answering calls (excluding retries and side work) | Typical use |
|---|---:|---|
| `direct_alias` | 1 | Compatibility aliases and fixed provider/model mapping. |
| `smart_router` | 1 | Automatic target selection without multi-model answer generation. |
| `moa` | N + aggregator | Reference models plus final aggregator. |
| `mov` | Depends on flow | General multi-model orchestration variants. |
| `passthrough` | 1 | Forward the original model ID through an explicitly configured passthrough provider policy. |

## Direct alias

```mermaid
flowchart LR
  A[model: gpt-4o-mini] --> B[route kind: direct_alias]
  B --> C[target: openai-fast]
  C --> D[provider model: gpt-4.1-mini]
```

Properties:

- no prompt rewrite
- no model scoring
- no judge
- no MoV
- normal fallback may still apply if configured

## Smart router

The smart router selects a single target. It can use rules, scoring, prefix-cache bookkeeping, and an optional judge-router model.

```mermaid
flowchart TD
  A[Request] --> B[Candidate list]
  B --> C[Hard filters: tools / JSON / vision / tags]
  C --> D[Keyword rule adjustments]
  D --> E[Prefix-cache affinity]
  E --> F[Optional judge-router score]
  F --> G[Weighted score]
  G --> H[Select one target]
  H --> I[Call upstream]
```

The capability filters are hard gates. A request that requires tools, JSON output, or vision will not be routed to a target that lacks that capability; if all candidates are filtered out, routing fails. Keyword rules are soft score adjustments unless `require: true` is set; matching required rules hard-filter candidates to the rule's `targets` or `tags`.

Auto checks each deployment against the model's output limit and available context. The output cap comes from the prepared upstream request, including Target defaults for fields the caller omitted. For a Responses request using the Chat shim, this check follows the conversion to Chat. A rejected deployment leaves other eligible replicas of the same model available. After a retryable failure, Auto prefers a different failure domain within the highest available account priority tier.

Streaming and stateful Responses require native candidates. Optional `multi_model: auto` escalation is skipped for incompatible streaming or shim requests, preserving a serviceable single-model path. See [Configuration](CONFIGURATION.md#score-normalization-and-compatibility) for versioned normalization, request-objective precedence and the estimate's limitations.

### Weighted score

```text
score(target) =
    w_quality     * target.quality_score
  + w_cost        * inverse_cost_score
  + w_latency     * latency_score
  + w_reliability * reliability_score
  + w_cache       * cache_affinity_score
  + w_capability  * capability_fit_score
  + w_sticky      * session_sticky_score
  + w_judge       * judge_score
  + 0.12 * complexity * clamp01(target.quality)
  + keyword_rule_score
  + metrics_health_adjustment
```

The default `candidate_max_v3` formula is retained. Opt-in `fixed_scale_v1` replaces only the cost/latency fits with fixed-scale exponentials and uses the fixed latency scale for health adjustment. It does not implement request-level monetary budgeting or two-stage Model/Deployment routing.

### Objectives

| Objective | Behavior |
|---|---|
| `balanced` | Balanced quality/cost/latency/reliability. |
| `quality` | Favors stronger targets and judge/router signals. |
| `cost` | Favors cheaper targets unless capability filters fail. |
| `latency` | Favors low-latency targets and cache affinity. |

## Prefix-cache bookkeeping

Prefix matching is optional because it adds state and can bias routing. It can be enabled globally, per route, or per request.

```mermaid
flowchart TD
  A[Request messages] --> B[Extract stable prefix]
  B --> C[Hash prefix]
  C --> D[Lookup target affinity]
  D --> E[Add cache score to smart-router score]
  F[Provider response usage] --> G[Extract cached_tokens when present]
  G --> H[Update prefix hash + target evidence]
```

XRouter stores hashes and numeric evidence, not raw prompt prefixes.

### Affinity formula

```text
recency = 0.5 ** (age_seconds / half_life_seconds)
strength = min(1, hits / 4)
cached = min(1, cached_tokens / 4096)
cache_affinity = clamp01(
  (0.55 * recency + 0.25 * strength + 0.20 * cached)
  * target_cache_support
)
```

Current keys are salted SHA256 over a selected text prefix; ordinary hits are not proof of provider cache reads. The full canonical HMAC and weak/strong evidence design remains a target, described in [chapter 3](design/03_TARGET_ROUTING.md).

## Judge router

The judge router is not the final answering model. It receives a compact route-selection prompt and returns structured JSON similar to:

```json
{
  "target": "openai-smart",
  "scores": {
    "openai-smart": 0.91,
    "or-sonnet": 0.83
  },
  "reason": "The request is complex code analysis and favors high quality."
}
```

The smart router treats judge scores as one weighted signal, not as an absolute command. If `judge.candidates` is configured, only that subset is sent to the judge and only that subset can receive judge-score boosts; other compatible candidates remain in the weighted router.

## Per-request cost control

With `max_request_cost_milli` set, Core checks each attempt before dispatch. Auto uses the currency of its routing profile. For Direct and MoV, the first paid reservation fixes the request currency. A missing target currency defaults to USD, and an omitted `unit_tokens` means 1,000 tokens. Core refuses unknown prices and incompatible currencies under a cap. It performs no exchange-rate conversion.

The reservation uses the prepared payload size and output limit, including Target defaults. Client fields take precedence over same-name defaults. For Chat, Core uses the larger limit when both limit names are present and accounts for all `n` choices. Without a request or model limit, cost estimation uses 1,024 output tokens per choice. Account TPM enforcement requires a declared limit. Neither check changes generation parameters.

A valid total can settle token usage. Cost settlement requires both input and output counts from the same protocol, consistent with any reported total. Missing or partial usage keeps the reservation. These estimates control later dispatches within the request and cannot guarantee the provider's final bill.

## MoV / MoA flows

XRouter currently exposes named flow implementations through `flow`. The generic route-level `stages` array is reserved for a future stage DSL and is rejected by config validation in this release, so production configs should use the explicit flow fields below instead of expecting arbitrary stage execution.

### 1. Parallel synthesize

```mermaid
flowchart TD
  A[User request] --> B[Reference A]
  A --> C[Reference B]
  A --> D[Reference C]
  B --> E[Aggregator]
  C --> E
  D --> E
  E --> F[Final answer]
```

Use for: reasoning, architecture, open-ended synthesis.

Reference outputs are passed to the aggregator as delimited user-role context, while the synthesis instruction stays in the system role. This keeps advisory model output lower privilege than configured router instructions.

### 2. Parallel judge select

```mermaid
flowchart TD
  A[User request] --> B[Candidate A]
  A --> C[Candidate B]
  A --> D[Candidate C]
  B --> E[Judge]
  C --> E
  D --> E
  E --> F[Selected best answer]
```

`parallel_judge_select_v2` assigns stable letters to successful candidates in configured order. A selection needs a listed letter and a confidence in the range 0.5 to 1. Otherwise Core returns the first successful candidate in that order. Both Chat and the Responses shim expose the reason in `xrouter.degrade_reason`. The `judge_select` evaluation event records the same reason and selected result ID. Codes include `judge_degraded:low_confidence`, `judge_degraded:invalid_response`, `judge_degraded:unknown_pick`, `judge_degraded:call_failed` and `judge_degraded:no_target`. A fallback after `judge_after_race_v1` retains the Race winner and uses the same reason codes.

### 3. Best-of-N self-consistency

`best_of_n_v2` starts with `sample_min` samples (default 3). If no answer has a strict majority among usable samples, it adds up to two new samples per batch until `sample_max` (default 5, maximum 16). A majority returns one original completion. Remaining disagreement triggers aggregation once, using the original generation settings.

Each sample has a distinct attempt and a stable index across batches. Sampling uses the existing diversity settings. Temperatures below 0.7 or absent start at 0.7 and rise by 0.05 per index up to 1.0. Higher configured temperatures and explicit seeds stay unchanged. The default `top_p` is 0.95. Fixed seeds and repeated settings can produce identical answers.

Voting normalizes text whitespace and JSON key order. V2 also groups equivalent JSON numbers such as `1`, `1.00` and `1e0` without rounding large integers or treating quoted strings as numbers. The legacy `best_of_n_self_consistency_v1` retains its fixed sample count and original numeric representation.

Use for: math, short reasoning, deterministic verification.

### 4. Propose / critique / revise

```text
proposer -> critic -> reviser
```

Use for: writing, plans, code review, document revisions.

### 5. Serial chain relay

```text
A drafts -> B improves -> C finalizes
```

Use for: staged refinement with specialized models.

### 6. Map-reduce specialists

**Current implementation:** this flow ID delegates to parallel synthesize. There is no actual planner/subtask expansion yet.

**Retained target design, not current behavior:**

```text
planner -> bounded structured subtasks -> allowed specialist policies -> reducer
```

Use for: broad analysis, multi-section documents, repo-level questions.

### 7. Verify then escalate

```text
cheap/mid answer -> verifier -> strong model only if verifier fails
```

Use for: cost control with correctness checks.

### 8. Cascade budget

```text
cheap -> mid -> strong
```

Use for: low-cost default with escalation on failure/weak output.

Current cascade has no currency ledger. It deduplicates the full target chain and returns the last result if none is acceptable; that result may still be a degraded HTTP 200. The cascade gate uses observable response signals only: HTTP success, incomplete/length finish reasons, optional visible-output threshold, and JSON parseability when the request asks for JSON.

### 9. Dual-path tool acting

With `dual_path_tool_acting_v2`, the fixed actor alone owns the tool conversation. The client executes tool calls. The actor can stream directly. Only route-configured `shadow_targets` act as posthoc observers. Each receives up to 4,000 characters of request text, at most 4,096 UTF-8 bytes of visible actor text, and flags for a tool call, refusal and truncation. These excerpts are transient. The observer receives no executable tools, actor call IDs or tool arguments. A target added only by request override receives the shadow task without the actor excerpt. Serial listeners require a complete response and cannot run with streaming Flow output.

Use for: agentic tasks where tool execution should remain controlled.

### 10. Shadow evaluation

The fixed primary of `shadow_evaluation_v1` can stream. This legacy flow is available to unbound routes. Shadow calls run asynchronously after the primary succeeds. Each distinct configured target other than the actual primary runs at most once. The scheduler applies the shadow count, background and total call limits, capacity, cost cap and remaining deadline. Background work has a 20-second ceiling. Missing capacity skips the attempt without changing the primary answer.

Each side evaluation uses the existing bounded `EvaluationEvent` sink and links the primary and candidate attempt IDs, execution plan, duration, HTTP status, output size and observed usage. An undispatched candidate has no result ID. Usage can remain unknown. A completed side call does not assign an answer-quality verdict. The persistent call journal covers actual dispatches and stores no excerpts or tool content.

Use for: model migration, regression sampling, route training data.

## v5: Degradation Guard / Race Strategy Family

XRouter v5 keeps a `race` strategy family for provider/runtime anomalies such as fixed reasoning-token clusters, incomplete responses, or unexpectedly short outputs. Race flows are configured as `kind: mov` routes:

| Flow | Behavior |
|---|---|
| `parallel_race_max_output_v1` | Run equivalent attempts in parallel; select the largest visible/output result. |
| `boundary_guard_race_v1` | Run attempts in parallel; penalize attempts whose reasoning-token count hits `boundary_start + boundary_step*k`. |
| `effort_ladder_race_v1` | Run the same target with several `reasoning.effort` values, then select by boundary-aware score. |
| `serial_boundary_escalate_v1` | Run primary first; escalate only when primary is incomplete, too short, or boundary-hit. |

The default boundary sequence is `516 + 518(n-1)`, but both start and step are route-level config values.
For `race.selection: fastest_acceptable`, XRouter returns the first successful non-degraded attempt and cancels remaining attempts; comparison-based selections still wait for all results.

See [Race details](DEGRADATION_GUARD_AND_RACE.md) and [streaming compatibility](OPENAI_COMPATIBILITY.md#explicit-streaming-flows) for the current selection and writer rules. The [flow chapter](design/04_FLOW_CONTRACTS.md) preserves the design goals and historical behavior.
