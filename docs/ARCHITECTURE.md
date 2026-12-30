# XRouter Architecture

## Goal

XRouter Core is a standalone Go gateway with an optional embedded Console. The separate Platform process manages teams, service grants, applications and usage in SQLite. It forwards authorized requests to Core, which owns routing and upstream execution. Both accept OpenAI-style requests.

The product is intentionally infrastructure-oriented:

- no vendor lock-in in the northbound API
- provider abstraction on the southbound side
- model ID as strategy selector
- explicit distinction between single-model routing and multi-model orchestration
- route decisions controlled by config, with request-level overrides when allowed

## Request lifecycle

```mermaid
flowchart TD
  A[Client request] --> B[Parse OpenAI-compatible body]
  B --> C[Extract model ID and xrouter controls]
  C --> D[Resolve route from config]
  D --> E{Route kind}
  E -->|direct_alias| F[Map to fixed target]
  E -->|smart_router| G[Filter deployments and rank logical models]
  E -->|mov/moa| H[Run multi-model flow]
  E -->|passthrough| I[Forward original model ID]
  G --> J[Pick an eligible deployment at dispatch]
  G -->|Eligible multi-model request| H
  F --> K[Call provider]
  J --> K
  H --> L[Aggregate/select/finalize]
  I --> K
  K --> M[Fallback when retryable]
  L --> N[Return OpenAI-shaped response]
  M --> N
  K -.-> O[Update metrics and prefix-cache BK]
  K -.-> P[Shadow/listener hooks]
```

## Core components

| Component | Responsibility |
|---|---|
| Go HTTP server | Exposes `/v1/chat/completions`, `/v1/responses`, `/v1/models`, health, metrics, and optional debug endpoints. |
| Strategy resolver | Converts request `model` into a configured route. Exact match wins over prefix match. |
| Provider client | Sends OpenAI-compatible requests to OpenAI, OpenRouter, or custom providers. |
| Smart router | Filters candidates, ranks models once per logical identity and selects a deployment within the allowed pool and priority tier. |
| Prefix-cache BK | Tracks prefix-hash affinity per target to improve repeated-prefix locality. |
| Judge router | Optionally adjusts the ranking of eligible models within a bounded probe budget. |
| MoV executor | Executes multi-model orchestration flows. |
| Metrics store | Tracks count, latency, and status by route/target. |
| Sticky store | Keeps session-to-target affinity when enabled. |

## Model ID dispatch

The incoming `model` field can be:

1. a virtual route ID, such as `xrouter/auto`
2. a direct alias, such as `gpt-4o-mini`
3. a prefix route, such as `xrouter/code/go`
4. a configured target ID, used directly as a single-target route
5. an unknown upstream model ID, handled by `unknown_model_policy`

Dispatch order:

```text
0. allowed explicit request target/targets direct override
1. exact route match
2. longest prefix across match_prefixes and route names ending in '*'
3. configured target ID
4. default route
5. unknown model policy
```

Exact match always wins over prefix match. This prevents broad prefixes from accidentally hijacking fixed aliases.
Configured target IDs are resolved before `routing.default_route`, so every target advertised by `/v1/models` remains directly reachable.

Unknown model passthrough is controlled only by `unknown_model_policy`. The resolver does not infer provider choice from whether a model ID contains `/`.

## Direct alias invariant

A `direct_alias` route must not rewrite messages, tools, tool choice, response format, or generation parameters. It only changes the upstream target/model mapping and removes XRouter-private fields before forwarding.

## Responses API handling

For `/v1/responses`:

- If the selected target supports native `/responses`, XRouter forwards to `/responses`.
- If the target only supports chat completions, XRouter maps common text fields into `/chat/completions` and wraps the result in a Responses-shaped object.

The shim covers the common text path. It does not pretend to implement full server-side conversation state.

Chat Completions `tool_calls` are preserved as Responses-style `function_call` output items when the shim is used.

## Runtime ownership and actual execution boundary

```text
request -> pinned RuntimeState -> request admission -> resolver / optional Judge
                                                    |
                          +-------------------------+-----------------------+
                          |                                                 |
                 direct/auto TypedPlan                           MoA/MoV/race algorithms
                          |                                                 |
                          +------------ one upstream lease -----------------+
                                       | global/account/target/call/RPM/TPM
                                       v
                                  provider HTTP
                                       |
                              settle + release + event

apply -> compile -> persist revision/pointer -> atomic active RuntimeState
            old requests keep old views; counters remain shared
```

A runtime view owns configuration, resolved endpoints, captured data keys, planner and clients. Request execution does not hold the configuration writer lock. Server writers serialize apply/rollback, enforce expected revision when supplied, and persist before activation. A same-manifest apply can refresh credentials but does not create a false predecessor.

Direct/auto execution compiles the **already selected** target order, rather than rescoring it through another planner. Advanced flows still use their explicit strategy algorithms; TypedPlan is not a universal DAG interpreter. All actual upstream work goes through the same lease boundary, including streams and optional work. The static plan is a useful core-strategy description, not an execution replay incorporating live Judge/cache/health observations or every auxiliary call.

### Statically linked extensions

The Core binary binds five extension points in `extensions.go`. Startup checks every required function. Each caller receives a value copy of the bindings. Replacing an implementation requires a source change and rebuild. Configuration and HTTP requests cannot load code or register handlers.

| Binding | Responsibility |
|---|---|
| `ProviderAdapter` | OpenAI-compatible request preparation, protocol support, SSE capture, usage and retry classification |
| `RoutingProbe` | Build a Judge request and return scores for eligible candidates, with an empty result on abstention |
| `ResponseGuard` | Check the first SSE event or classify complete Race evidence as pass, fail or unknown |
| `EventSink` | Receive diagnostic events in a bounded in-memory sink with drop accounting |
| `FlowCompiler` | Compile supported MoV contracts into typed nodes with call and parallelism bounds |

The scheduler, request scope, journal, HTTP transport and downstream writer remain under Core control. These bindings grant no additional model calls. The diagnostic sink is separate from the persistent call journal.

### Attempt correlation

Core generates an execution `plan_id` for each inference request before the routing probe. The optional `plan_id` and `node_id` in `xrouter.call.v1` link dispatched attempts to their plan and stage. They come from the execution site, including repeated stages on one target, parallel samples and the selected writer. A retry within a deployment node has its own `attempt_id`. The auxiliary nodes `router_judge`, `listener_N` and `shadow_N` share the plan ID and remain outside the static core-strategy call bound.

Journal start, terminal and recovered interruption records preserve these identifiers. Consumers must allow both fields to be absent on historical records and work outside an inference plan. They should use the recorded attempt ID to join events and leave missing stage identities unknown.

`best_of_n_self_consistency_v1` groups canonical JSON or whitespace-normalized text and returns an original completion when a strict majority of usable samples agrees. With no majority it synthesizes through the configured aggregator, without calling the samples again. This is exact-form consistency, not a proof of semantic correctness. `allow_partial=false` rejects failed required MoA references or self-consistency samples; `true` still requires at least one usable sample. Judge-selected answers retain their original completion metadata.


## Current versus full algorithm design

The maintained [Chinese algorithm handbook](design/README.md) separates current target-based scoring from the full two-stage Model/Pool/Target design. A type or helper with a two-stage name is not evidence of live deployment selection. Pool selection, semantic probes, conditional Judge activation, request currency budgeting and several advanced flow contracts remain incomplete. The preserved target standard is not reduced to match those gaps.
