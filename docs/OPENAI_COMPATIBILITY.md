# OpenAI Compatibility

## Managed Platform entry

The Platform exposes Chat Completions, Responses and caller-scoped `/v1/models`.
Its `model` is an authorized service ID, not an internal Target. It signs canonical
body, application/service identity, path, expiry and runtime revision for Core.
Resource overrides are rejected. It does not retry inference; SSE and cancellation
are forwarded. The Platform JSON limit is 4 MiB. Its default 120-second total
deadline (`-request-timeout`) starts at ingress, including body reads and streaming;
upload does not reset the timeout. Slow bodies return 408, oversized bodies 413,
and a deadline before Core response headers returns 504 without replay. After
response commitment, cancellation closes the stream without appending a synthetic
JSON error. Per-request socket deadlines are cleared for subsequent keep-alive requests.
Core native/shim constraints remain applicable. No Embeddings, image generation,
Anthropic native endpoint or content moderation is added.

Platform rejects all client `X-XRouter-*` headers before dispatch. Managed Core
accepts only its trusted signature header and rejects other execution headers,
top-level `xrouter` / `_xrouter*` fields and the same fields inside `extra_body`.
Ordinary message content is not recursively interpreted as control data. The
accepted `X-Session-ID` is namespaced with the signed application ID via an
unambiguous hashed tuple; client `user` and `X-Request-ID` never establish ownership.

The protected Admin capability endpoint and compiler enforce the [service contracts](CONFIGURATION.md) for `direct_v1`, `auto_v1` and `mov_v2`. A route may support a non-streaming request while rejecting its streaming counterpart.

XRouter is not a full OpenAI API clone. It implements the compatibility surface needed for routing OpenAI-style model calls.

## Supported endpoints

```text
POST /v1/chat/completions
POST /v1/responses
GET  /v1/models
```

## Chat Completions

XRouter accepts standard chat completion fields and removes the private `xrouter` field before forwarding upstream.

Commonly preserved fields include:

- `messages`
- `temperature`
- `top_p`
- `max_tokens`
- `stream`
- `tools`
- `tool_choice`
- `response_format`
- provider-specific fields used by OpenRouter, where applicable

The selected target controls the final upstream model ID.

## Streaming

Direct and smart-routed streaming use upstream passthrough.

Retryable upstream failures can fall back before any response is written. Once an upstream streaming response is written to the client, XRouter returns that response as-is and does not append a second XRouter error object.

The persistent call record separates transport `phase` / numeric HTTP `status`
from optional native `response_status` (`completed`, `failed`, `incomplete`).
HTTP 200 followed by `response.failed` is still a completed HTTP attempt but has a
failed generation outcome. This metadata never triggers retry or replacement of a
committed stream. No observed terminal event means no `response_status`, not a
fabricated success; historical records remain unclassified. Chat refusals and shim
wrapper status are not mislabeled as native Responses terminal events. Missing
stream usage stays unknown. Refusal/tool deltas and SSE errors are forwarded as
received and are not saved as content in the journal. Core joins all `data:` lines in an SSE event before reading usage, terminal status, errors and actor deltas. An observed error or failed or incomplete generation suppresses posthoc observation. A line or combined event payload over 64 KiB is skipped for telemetry until the next event boundary. Forwarding continues byte for byte.

Native terminal event shapes follow the [official OpenAI Responses streaming-event reference](https://developers.openai.com/api/reference/resources/responses/streaming-events).

### Explicit streaming flows

For `parallel_synthesize_v2`, references always run with `stream=false` and without tools or streaming options. The reducer starts only when all required references succeed or the configured `quorum` is met. Its input includes only successful reference text. A request needs enough calls for the configured references and one reducer before any dispatch. The original tools, streaming options and generation settings belong to the final writer.

Chat writers use Chat SSE. Responses writers and their fallbacks require native Responses SSE. Streaming synthesis accepts stateless string or array input. A native reference contributes completed text. A Chat-only reference uses the restricted input conversion below. Unsupported conversions, stateful synthesis, serial listeners and flows that need a complete result for selection return HTTP 400 before dispatch. There is no streaming shim.

For [streaming Race](DEGRADATION_GUARD_AND_RACE.md#streaming-race), `hedged_race_v1` accepts the default or `fastest_acceptable` selection. `parallel_race_max_output_v1` and its aliases require explicit `fastest_acceptable`. Only the first eligible event can acquire the writer. Full-result ranking, custom boundary or length checks, tool calls and structured-output checks require non-streaming Race. The native Responses path requires stateless input.

`dual_path_tool_acting_v2` keeps one actor across tool turns. Its Chat stream or native Responses stream preserves tool call IDs and deltas. Native Responses can use prior response or conversation state on that actor. The non-streaming path also supports a Chat-only actor through the restricted shim. The unbound `shadow_evaluation_v1` route can stream its fixed primary. [Posthoc observers and shadows](STRATEGIES.md#9-dual-path-tool-acting) never write to the foreground stream.

The gateway checks the upstream status, `text/event-stream` media type and first complete protocol event before committing a Flow response. The first event including leading comments is limited to 64 KiB or the configured upstream body limit, whichever is smaller. A heartbeat, malformed first event, error, end marker or empty stream cannot select a writer. A reducer may try an explicit fallback before commitment. A non-retryable HTTP error stops fallback. If no writer qualifies, the gateway preserves an available upstream HTTP failure or reports a gateway error. After commitment it forwards the selected bytes, including later errors, without replay or splicing.

A smart route with `multi_model: auto` keeps the compatible single-model path for streaming or unrepresentable shim requests. Explicit `multi_model: always` uses the selected flow's compatibility rules. Stateful and streaming Responses Auto candidates require native Responses support. Legacy MoA and other unsupported flows require `stream=false`.

## Responses

`/v1/responses` has two paths:

1. Native passthrough when the target protocol, model capability and provider all support `/responses`.
2. Explicit Chat shim when the selected target supports `/chat/completions` and the request is representable. A target pinned to `protocol: chat` is not silently sent to `/responses`.

Direct and Auto preserve their resolved target/fallback order across both protocols. A healthy Chat-shim primary is not bypassed merely because a later fallback supports native Responses. Each eligible entry is attempted through its supported protocol; only retryable failures continue to the next target. Requests requiring native semantics skip Chat-only targets without attempting or rewriting them. Streaming retains native-target order and stops switching targets after the response is committed.

The shim maps:

| Responses field | Chat field |
|---|---|
| `instructions` | `system` message |
| `input` string | `user` message |
| `input` message array | `messages` |
| `max_output_tokens` | `max_tokens` |
| `temperature`, `top_p`, `tools`, `tool_choice` | forwarded when representable |

The response is wrapped into a Responses-shaped object with `output_text` and `output` items. Text answers become an output message. Chat Completions `tool_calls` are preserved as Responses-style `function_call` output items so tool-only assistant messages are not dropped.

Chat `message.refusal` is preserved as a Responses `refusal` content item, not replaced with an empty text answer. It can coexist with text or tool-call output; a refusal alone does not change the existing finish-reason/status mapping.

Those assistant output messages can be replayed in a later request's `input`. The shim maps refusal parts back to Chat `message.refusal`, with `content: null` for refusal-only messages and the original text/image content otherwise. Multiple refusal parts are joined in input order with newlines. Refusal parts in non-assistant messages, missing/non-string refusal values, and unrelated unsupported content remain errors. Function calls and tool results retain their existing history mapping.

Shim responses include `x-xrouter-responses-shim: true`.

Advanced hosted state semantics are not implemented by the shim. Requests containing `previous_response_id` or `conversation` require a native Responses target. If native Responses targets return retryable upstream failures for those stateful requests, XRouter preserves the native failure status/body instead of rewriting the request as a shim `unsupported_state` client error.

## Unknown model policy

When `unknown_model_policy` is `reject`, XRouter returns an error for unknown models. This is the default and it does not dynamically forward slash-style provider slugs.

When set to `passthrough_openai`, unknown `model` IDs are sent unchanged to the configured `openai` provider. When set to `passthrough_openrouter`, they are sent unchanged to the configured `openrouter` provider. The policy selects the provider explicitly; model-name shape does not override it.

## Explicit shim subset

The shim translates flat Responses function-tool definitions into Chat function definitions, preserves parallel `function_call` IDs and `function_call_output` messages, and maps function `tool_choice`. `text.format` supports `json_schema`, `json_object` and `text`; `reasoning.effort` maps to Chat `reasoning_effort` where the provider accepts it. Input messages support text and image content, including image detail. Actual model/provider acceptance of all generation fields still depends on that provider.

Requests using `previous_response_id`, `conversation`, hosted prompt references, built-in tools, file/audio input, `background=true`, `store=true`, or nonrepresentable reasoning/state fields require a native Responses target. The shim reports an explicit error instead of silently dropping these semantics. It does not store response objects, provide background polling, or perform web/file search on behalf of a model. Streaming shim is unsupported; use native Responses streaming or non-streaming Chat conversion.

Nonrepresentable or invalid shim input returns HTTP 400 before any upstream call, including on MoA routes. Conversion errors are not reported as a 502 upstream failure. Actual reference/aggregation execution failures retain their existing server/upstream error handling.

When a Chat finish reason is `length` or `content_filter`, the wrapper reports `status: incomplete` and the corresponding reason, rather than a false successful completion. Original tool-call IDs and the requested `parallel_tool_calls` flag are preserved. Missing Chat choices/messages are upstream-format errors, not empty successful Responses objects. Wrapped usage reflects the chosen final Chat completion only; it is not the sum of all upstream work in a multi-model strategy.

For direct/auto fallback, a positive non-retryable HTTP status stops retrying; a 400 must not be retried on another model. A client cancellation also stops new work. HTTP redirects are not automatically followed by provider clients. Rewritten non-streaming response bodies receive the correct Content-Length. Once a streaming response starts, no second provider response or appended error object is written. The configured whole-request timeout applies to streaming as well.

The public request deadline also bounds reading the incoming JSON body. Slow incomplete uploads return HTTP 408 `request_timeout`, with no admission or provider call. The read deadline is cleared after body processing so it does not carry over to another keep-alive request; no separate streaming write timeout is introduced.

If all native Responses attempts fail and no compatible Chat shim target exists, the final native status/body is preserved even for retryable statuses such as 429 or 503. The absence of a fallback must not replace a meaningful provider failure with a local no-shim error.

## Race response validity

The 2026-09-08 correctness patch requires a successful Race result to be a valid Chat completion envelope: nonempty choices, a message for each choice, and text, refusal or well-formed function tool calls. Non-JSON HTTP 200 bodies, missing messages and empty outputs cannot win a Race. If the selected failure is a malformed 2xx response and no valid result exists, the MoV handler returns HTTP 502 instead of forwarding a false successful completion. Valid tool-only completions are not parse failures; a configured visible-length guard remains separate. This does not validate answer correctness, an output JSON Schema, or a function's argument schema. The existing policy that may return a valid-but-degraded result remains unchanged.
