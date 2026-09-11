# OpenAI Compatibility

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

Explicit MoV/MoA flows reject streaming because intermediate outputs must be collected before finalization. A smart route with `multi_model: auto` instead keeps the compatible single-model path when the request streams or cannot be represented by the multi-model Chat shim. It does not change `stream` to false. Explicit `multi_model: always` and explicit MoV/MoA selection retain their protocol errors; they are not silently downgraded. Stateful/streaming Responses Auto candidates must support native Responses.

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
