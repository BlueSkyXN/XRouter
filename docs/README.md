# XRouter Documentation

This directory is the maintained documentation surface for XRouter. It should describe the checked-in Go gateway, config files, workflows, and release behavior as they exist in this repository.

## 中文算法与实现手册

先按[界面指南](../web/USAGE.md)操作 Console 和 Platform。配置可用的路由与预算时，查阅[配置字段](CONFIGURATION.md)和[策略说明](STRATEGIES.md)。[算法手册](design/README.md)保留十类 MoV、四类 Race、16 条教学路由和 83 项历史能力对照。原设计与伪代码位于 `design/reference/`，当前支持范围见[实施状态](IMPLEMENTATION_STATUS.md)。

## First Reads

- [Platform and Console](PLATFORM.md): builds, credentials and local integration.
- [Implementation status](IMPLEMENTATION_STATUS.md): actual M0–M5 delivery boundaries.

Read these files in order when onboarding or reviewing a change:

| File | Use it for |
|---|---|
| [../README.md](../README.md) | Product summary, quick start, API surface, repository layout, and examples. |
| [ARCHITECTURE.md](ARCHITECTURE.md) | Runtime architecture, request lifecycle, route dispatch order, and invariants. |
| [CONFIGURATION.md](CONFIGURATION.md) | Canonical config schema, route kinds, provider targets, request overrides, and security-sensitive fields. |
| [OPERATIONS.md](OPERATIONS.md) | Local runbook, production deployment baseline, smoke checks, and troubleshooting. |
| [RESTORE.md](RESTORE.md) | 成套备份、迁入新目录、恢复游标和回滚的验证方法。 |
| [EVALUATIONS.md](EVALUATIONS.md) | 显式批量评测、版本对照、调用记录与已知限制。 |
| [OPENAI_COMPATIBILITY.md](OPENAI_COMPATIBILITY.md) | OpenAI-compatible endpoint support and explicit compatibility limits. |
| [TESTING_AND_CI.md](TESTING_AND_CI.md) | Local validation commands and GitHub Actions coverage. |
| [PERFORMANCE.md](PERFORMANCE.md) | 代码瘦身范围、实测前后数据、复测步骤与不变的行为边界。 |
| [RELEASING.md](RELEASING.md) | Tag-driven release packaging and GHCR publication behavior. |

## Strategy And Routing

| File | Use it for |
|---|---|
| [STRATEGIES.md](STRATEGIES.md) | Route types, smart routing, MoV/MoA, request overrides, and operational patterns. |
| [DEGRADATION_GUARD_AND_RACE.md](DEGRADATION_GUARD_AND_RACE.md) | Race flows, degradation guard semantics, boundary checks, and cascade budget behavior. |
| [BACKGROUND.md](BACKGROUND.md) | Product background and why XRouter treats `model` as a strategy entrypoint. |
| [PRODUCT_DESIGN.md](PRODUCT_DESIGN.md) | Product positioning and user-facing design principles. |
| [strategy/XROUTER_STRATEGY_DESIGN_FULL.md](strategy/XROUTER_STRATEGY_DESIGN_FULL.md) | Long-form source material. Do not copy this wholesale into public entry docs. |

## Migration And History

| File | Use it for |
|---|---|
| [GO_ONLY_MIGRATION.md](GO_ONLY_MIGRATION.md) | What changed when the project was formalized as a Go-only root module. |

Local execution logs and transient handoffs remain in ignored `local/`. The preserved design standards in `design/reference/` are an intentional tracked reference set with recorded original digests, so a Git-only checkout does not lose the algorithm requirements.

## Documentation Rules

- Keep `config.example.json` as the canonical runnable config. Documentation examples must match it or explain why they intentionally differ.
- Keep route IDs, target IDs, config keys, HTTP headers, environment variables, and CLI commands in English.
- Do not describe XRouter as an OpenRouter clone or full OpenAI API clone.
- Do not claim live provider validation unless a real upstream call was run and the command is recorded.
- When behavior changes, update the closest user-facing doc and, when relevant, `OPENAI_COMPATIBILITY.md`.
- When config schema changes, update `CONFIGURATION.md`, `config.example.json`, defaults, validation, and focused tests together.
- When release packaging changes, update `RELEASING.md` and read `.github/AGENTS.md` before editing workflows.

## Validation For Docs PRs

For docs-only PRs, run at least:

```bash
scripts/check-docs.sh
git diff --check
```

If examples, config snippets, Docker behavior, or release commands changed, also run the relevant repository checks from [TESTING_AND_CI.md](TESTING_AND_CI.md).
