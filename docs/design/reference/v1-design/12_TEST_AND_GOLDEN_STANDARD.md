# 12｜测试、Golden Case 与基准标准

- 文档状态：Normative Verification Specification
- 目标版本：`xrouter/v1`

## 1. 测试目标

XRouter 的核心不是单一 HTTP Handler，而是算法决策和有界执行。因此测试必须同时覆盖：

```text
Current Behavior Baseline
Algorithm Golden Cases
Contract Tests
Scheduler Invariants
Flow Semantics
Protocol Compatibility
Runtime Revision
Performance Bounds
```

## 2. 测试分层

```text
Unit
├── Feature
├── Eligibility
├── Score Component
├── Guard
├── Error Classification
└── Flow Bounds

Golden
├── Route Decision
├── Candidate Scores
├── Probe Plan
├── Activation
├── Execution Plan
└── Plan Variant

Component
├── Provider Adapter
├── Scheduler
├── State Store
├── Semantic Index
└── Event Sink

Integration
├── Public API
├── Admin API
├── Runtime Apply
├── Flow Execution
└── Core + Panel Contract

System
├── Non-live Smoke
├── Docker
├── Release Package
└── Upgrade / Rollback
```

## 3. Golden Case 定义

Golden Case 给定固定输入、固定 Runtime Revision 和固定动态状态，要求得到固定决策或执行计划。

```yaml
case_id: smart-code-tools-001
runtime_revision: test-runtime-v1
mode: plan
request: {}
dynamic_state: {}
expected: {}
```

### 3.1 必需字段

```text
case_id
runtime_revision
mode
request
expected.matched_route
expected.features
expected.eligibility
expected.selected_model_or_pool
expected.fallbacks
expected.activation
expected.plan
```

### 3.2 浮点标准

- Golden 中分数保留 6 位；
- 比较使用固定绝对误差，例如 `1e-6`；
- 排序先按标准 Tie-break，不能依赖 Go Map 遍历顺序。

## 4. 当前版本基线测试

迁移前应固化：

```text
├── Exact Route 优先于 Prefix
├── Configured Target 优先于 Default Route
├── Direct Alias 不改 Prompt
├── Unknown Model Policy
├── Tools / Vision / JSON Hard Filter
├── Prefix Cache 可以改变候选排序
├── Runtime Failure 可以降低 Target 排名
├── Native Responses 与 Shim 分支
├── Race Boundary Detection
└── CI / Smoke 行为
```

基线测试不是要求保留当前 Bug；确定 Bug 应建立“当前失败、新实现通过”的回归测试。

## 5. 必须新增的 P0 回归

```text
TestPlanNeverCallsExternalProbe
TestDryRunNeverCallsRouterJudge
TestPreviewMayCallProbeButNotAnswerModel
TestJudgeOverrideCanEnableAndDisable
TestShadowNodeCallsEachTargetExactlyOnce
TestResponsesNestedInputAffectsFeatures
TestCriticFailureIsNotSilentlyIgnored
TestFlowShapeFailsDuringCompile
```

## 6. Product Invariant Tests

### 6.1 Core 独立

```text
TestCoreStartsWithoutPanel
TestCoreContinuesAfterPanelDisconnect
```

### 6.2 Panel 不复制算法

Panel Preview 集成测试必须调用 Core Admin API；不得在 Panel 测试中出现独立评分期望实现。

### 6.3 Direct Fast Path

```text
TestDirectSkipsFeatureAndProbePath
TestDirectOnlyChangesModelAndPrivateFields
TestDirectStreamingCommitsAfterFirstValidEvent
```

### 6.4 Smart 单模型

```text
TestSmartPlanHasOnePrimaryAnswerWriter
TestSmartDoesNotActivateFlowWhenModeNever
```

## 7. Route Resolver Golden

覆盖：

```text
Exact
Longest Prefix
Default
Unknown Reject
Explicit Passthrough
Override Allowed
Override Denied
Route/Target Conflict Compile Failure
Prefix Conflict Compile Failure
```

## 8. Feature Extractor Tests

### 8.1 Chat

```text
string content
multipart text
image_url
tools
tool_choice none / required
response_format json_object / json_schema
multi-turn
```

### 8.2 Responses

```text
input string
message array
nested content array
input_text
input_image
instructions
previous_response_id
conversation
function call output
```

### 8.3 不变量

```text
├── 同一 Request 只提取一次
├── 普通文本提到 image_url 不等于视觉请求
├── tool_choice=none 不要求 tools
└── Stateful Responses 正确要求 Native
```

## 9. Scoring Tests

每个分项独立测试：

```text
Quality Fit
Capability Surplus
Reliability Posterior
Expected Cost
Latency Fit
Load Penalty
Sticky
Cache Affinity
Rule Adjustment
Semantic Adjustment
Judge Adjustment Cap
Uncertainty
```

### 9.1 绝对尺度

```text
TestAddingVeryExpensiveIrrelevantCandidateDoesNotChangeExistingCostFit
TestAddingVerySlowIrrelevantCandidateDoesNotChangeExistingLatencyFit
```

### 9.2 Tie-break

```text
TestEqualScoresUseReliabilityThenCostThenLatencyThenID
```

### 9.3 Hard Filter

```text
TestHighScoreCannotBypassRequiredCapability
```

## 10. Semantic Probe Tests

```text
TestVectorsAreNormalizedAtBuild
TestDimensionMismatchFailsBuild
TestPerLabelTopMScore
TestThresholdCausesAbstain
TestMarginCausesAbstain
TestEmbeddingFailureCausesAbstain
TestEvalSamplesNotInRuntimeIndex
TestIndexAtomicSwap
```

样本评测集至少包含：

```text
simple → complex false positive
complex → simple false negative
task_type confusion
low-similarity abstain
near-tie abstain
```

## 11. Router Judge Tests

```text
TestJudgeOnlySeesEligibleCandidates
TestJudgeCannotSelectUnknownCandidate
TestJudgeAdjustmentIsBounded
TestJudgeTimeoutFallsBackToBaseScore
TestJudgeMalformedJSONFallsBack
TestPlanModeDoesNotExecuteJudge
TestPreviewModeDoesNotUpdateHealth
```

Judge Prompt 使用 Mock Provider 验证，不依赖真实模型。

## 12. Affinity Tests

```text
TestPrefixDoesNotStoreRawPrompt
TestWeakEvidenceScoreIsCapped
TestStrongEvidenceRequiresCachedTokens
TestOrdinarySuccessDoesNotSelfReinforceWithoutBound
TestAffinityExpiresByTTL
TestAffinityCannotOverrideCircuitOpen
TestAffinityCannotOverrideSoftLoadLimit
TestDifferentEndpointFingerprintsDoNotShareStrongAffinity
```

## 13. Fallback Tests

```text
TestRetryableErrorFallsBack
TestClientErrorDoesNotFallback
TestFallbackPrefersDifferentFailureDomain
TestFallbackRespectsBudget
TestFallbackStopsAtMaxAttempts
TestProviderRetryAfterCreatesCooldown
```

## 14. Guard Tests

每个 Guard 独立：

```text
HTTPStatusGuard
EmptyOutputGuard
IncompleteGuard
MinVisibleTokensGuard
JSONValidityGuard
ToolCallValidityGuard
StreamFirstEventGuard
ReasoningBoundaryGuard
```

Reasoning Boundary 必须覆盖：

```text
start
start ± tolerance
start + n*step
non-boundary
missing reasoning tokens
```

## 15. Race Tests

```text
TestParallelRaceWaitsWhenSelectorNeedsComparison
TestFirstAcceptableCancelsLosers
TestHedgeStartsAfterDelay
TestHedgeDoesNotStartWhenPrimaryFinishesEarly
TestAcceptanceRunsBeforeSelection
TestAllAttemptsFailReturnsDefinedError
TestRaceBudgetCapsAttempts
```

使用 Fake Clock，避免真实等待造成不稳定测试。

## 16. Flow Contract Tests

### 16.1 Parallel Synthesize

```text
minimum_successes
reference diversity
reducer is final writer
partial failure
output limits
```

### 16.2 Judge Select

```text
candidate anonymity
stable randomized order
low-confidence policy
optional polisher
```

### 16.3 Best-of-N

```text
early stop at agreement
continue to n_max
normalizer behavior
disagreement escalation
```

### 16.4 Propose / Critique / Revise

```text
critic schema
minimum critic successes
issue merge
reviser input
critic failure policy
```

### 16.5 Serial Chain

```text
stage contract
no unlimited context accumulation
stage failure policy
```

### 16.6 Map-Reduce

```text
planner schema
max_subtasks
allowed specialist policy
max_depth=1
reducer final writer
```

### 16.7 Verify Then Escalate

```text
pass
fail
abstain
verifier failure
fresh_retry
improve_previous
```

### 16.8 Cascade

```text
cumulative budget
stage acceptance
fresh retry
stop on acceptable
```

### 16.9 Dual Path

```text
only actor owns executable tool calls
observer cannot alter tool state
posthoc does not block
```

### 16.10 Shadow

```text
non-blocking
drop when busy
one call per node/target
evaluation event
```

## 17. Scheduler Tests

### 17.1 Invariants

```text
TestEveryAcquireIsReleased
TestMaxInflightCallsNeverExceeded
TestProviderLimitNeverExceeded
TestTargetLimitNeverExceeded
TestPerRequestCallBudget
TestPerRequestParallelBudget
TestMemoryBudget
TestDeadlinePropagation
TestClientCancelReleasesLeases
```

### 17.2 Priority

```text
TestBackgroundDoesNotBlockEssential
TestEnhancementDroppedBeforeEssential
TestQueueIsBounded
TestQueueTimeout
```

### 17.3 Plan Variant

```text
TestFullSelectedWhenCapacityAvailable
TestReducedSelectedWhenEnhancementUnavailable
TestSingleStrongFallback
TestNoUnvalidatedVariantCanExecute
```

### 17.4 Deployment Selector

```text
TestHighestPriorityTierPreferred
TestWeightedPowerOfTwoChoosesLowerLoad
TestStickyHonoredBelowSoftLimit
TestStickyBrokenAboveSoftLimit
TestFallbackCrossesFailureDomain
```

## 18. Protocol Compatibility Tests

### 18.1 Chat

```text
messages
tools
tool_choice
response_format
stream
provider-specific passthrough fields
```

### 18.2 Responses

```text
native passthrough
shim text
shim function calls
stateful request rejects shim
streaming requires native
metadata
usage conversion
```

### 18.3 Loss Matrix

对每一种协议转换断言：

```text
lossless
lossy with explicit marker
unsupported with explicit error
```

## 19. Runtime Contract Tests

```text
TestUnknownManifestFieldRejected
TestDuplicateYAMLKeyRejected
TestRevisionDeterministic
TestFailedApplyKeepsOldSnapshot
TestAtomicSwapUsesOneRevisionPerRequest
TestRollbackRecompilesManifest
TestEventContainsRuntimeRevision
TestSecretsRedacted
```

## 20. Panel Contract Tests

```text
TestPanelPublishesCompleteManifest
TestPanelPreviewUsesCoreAdminAPI
TestPanelStopsWithoutAffectingCore
TestPanelRollbackActivatesOldRevision
TestSQLiteMigration
```

不要求浏览器 E2E 覆盖所有页面；重点覆盖 Control Plane Contract。

## 21. Event Tests

```text
DecisionEvent required fields
PlanEvent bounds
AttemptEvent error class and usage
EvaluationEvent references
Event Sink backpressure
Event drop metrics
Secret redaction
Prompt non-recording default
```

## 22. Performance Benchmarks

必须提供：

```text
BenchmarkRouteExact
BenchmarkRoutePrefix1000
BenchmarkFeatureChat
BenchmarkFeatureResponses
BenchmarkScore10Targets
BenchmarkScore100Targets
BenchmarkSemanticScan200
BenchmarkSemanticScan1000
BenchmarkPlanInstantiation
BenchmarkDynamicStateSnapshot
```

记录：

```text
ns/op
B/op
allocs/op
```

性能目标优先级：

```text
1. 减少不必要上游调用
2. 限制并发和内存
3. 减少重复解析与复制
4. 预计算静态结构
5. 再考虑微优化
```

## 23. Fuzz Tests

建议：

```text
FuzzOpenAIRequestDecode
FuzzResponsesContentExtraction
FuzzRuntimeManifestDecode
FuzzPrefixCanonicalization
FuzzGuardJSONExtraction
FuzzProtocolShim
```

## 24. CI 标准

保留当前已有 CI 能力并扩展：

```text
gofmt
go vet
go test
go test -race
docs / examples contract
non-live smoke
release snapshot
Docker build
```

新增：

```text
golden tests
manifest schema tests
benchmark smoke，不做严格性能门槛
panel control-plane integration
```

## 25. Golden 更新规则

Golden 变化必须在 PR 中回答：

```text
为什么变化
属于 Bug 修复还是算法版本升级
哪些请求会改变 Route / Target / Flow
费用和延迟的预期影响
是否需要提升算法版本
```

禁止无说明批量重写 Golden。

## 26. 完成定义

一项算法实现只有同时满足：

```text
规范存在
+ 单元测试
+ Golden Case
+ Explain 字段
+ Plan Bounds
+ Scheduler 覆盖
+ Event 追踪
```

才算完成。
