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

MoV/MoA flows generally require collecting intermediate outputs before finalization. XRouter therefore rejects or downgrades streaming for multi-model flows rather than returning a misleading partial stream.

## Responses

`/v1/responses` has two paths:

1. Native passthrough when the target protocol, model capability and provider all support `/responses`.
2. Explicit Chat shim when the selected target supports `/chat/completions` and the request is representable. A target pinned to `protocol: chat` is not silently sent to `/responses`.

The shim maps:

| Responses field | Chat field |
|---|---|
| `instructions` | `system` message |
| `input` string | `user` message |
| `input` message array | `messages` |
| `max_output_tokens` | `max_tokens` |
| `temperature`, `top_p`, `tools`, `tool_choice` | forwarded when representable |

The response is wrapped into a Responses-shaped object with `output_text` and `output` items. Text answers become an output message. Chat Completions `tool_calls` are preserved as Responses-style `function_call` output items so tool-only assistant messages are not dropped.

Shim responses include `x-xrouter-responses-shim: true`.

Advanced hosted state semantics are not implemented by the shim. Requests containing `previous_response_id` or `conversation` require a native Responses target. If native Responses targets return retryable upstream failures for those stateful requests, XRouter preserves the native failure status/body instead of rewriting the request as a shim `unsupported_state` client error.

## Unknown model policy

When `unknown_model_policy` is `reject`, XRouter returns an error for unknown models. This is the default and it does not dynamically forward slash-style provider slugs.

When set to `passthrough_openai`, unknown `model` IDs are sent unchanged to the configured `openai` provider. When set to `passthrough_openrouter`, they are sent unchanged to the configured `openrouter` provider. The policy selects the provider explicitly; model-name shape does not override it.

## Explicit shim subset

The shim translates flat Responses function-tool definitions into Chat function definitions, preserves parallel `function_call` IDs and `function_call_output` messages, and maps function `tool_choice`. `text.format` supports `json_schema`, `json_object` and `text`; `reasoning.effort` maps to Chat `reasoning_effort` where the provider accepts it. Input messages support text and image content, including image detail. Actual model/provider acceptance of all generation fields still depends on that provider.

Requests using `previous_response_id`, `conversation`, hosted prompt references, built-in tools, file/audio input, `background=true`, `store=true`, or nonrepresentable reasoning/state fields require a native Responses target. The shim reports an explicit error instead of silently dropping these semantics. It does not store response objects, provide background polling, or perform web/file search on behalf of a model. Streaming shim is unsupported; use native Responses streaming or non-streaming Chat conversion.

When a Chat finish reason is `length` or `content_filter`, the wrapper reports `status: incomplete` and the corresponding reason, rather than a false successful completion. Original tool-call IDs and the requested `parallel_tool_calls` flag are preserved. Missing Chat choices/messages are upstream-format errors, not empty successful Responses objects. Wrapped usage reflects the chosen final Chat completion only; it is not the sum of all upstream work in a multi-model strategy.

For direct/auto fallback, a positive non-retryable HTTP status stops retrying; a 400 must not be retried on another model. A client cancellation also stops new work. HTTP redirects are not automatically followed by provider clients. Rewritten non-streaming response bodies receive the correct Content-Length. Once a streaming response starts, no second provider response or appended error object is written. The configured whole-request timeout applies to streaming as well.

If all native Responses attempts fail and no compatible Chat shim target exists, the final native status/body is preserved even for retryable statuses such as 429 or 503. The absence of a fallback must not replace a meaningful provider failure with a local no-shim error.
