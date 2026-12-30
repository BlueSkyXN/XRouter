# 10｜怎样证明没有无意退步，以及怎样测真正收益

[返回目录](README.md) · [测试基础](../TESTING_AND_CI.md)

## 1. 两种证明不要混为一谈

**行为对照**证明固定输入下公式/分支是否改变；**真实质量实验**评估模型输出是否更好。前者不能替代后者。保留全部旧目标说明设计范围未缩减，也不等于已实现所有目标。

本次新增差分脚本会从本地 Git 历史或保留的旧 Go 目录复制到隔离临时目录，分别编译运行同一组探针，再比较输出。没有连接真实 provider，不给旧版补造原本没有的能力。

## 2. 三组历史对照

```bash
python3 scripts/compare-legacy-algorithms.py \
  --baseline 61db4db --output local/design-20260905/evidence/legacy-comparison

python3 scripts/compare-legacy-algorithms.py \
  --baseline 16230ff --output local/design-20260905/evidence/review-comparison

python3 scripts/compare-legacy-algorithms.py \
  --legacy-tree local/xrouter-v5-go --output local/design-20260905/evidence/v5-comparison
```

需要完整交付 ZIP 或完整 Git 历史；浅克隆缺少对应提交时先补齐指定历史，不能把“找不到基线”记为通过。只克隆 Git 不含 local 旧 Go 包，第三项应报告无法执行，不伪造比较结果。

每组 **1,557 条记录**：8 条特征；8 请求×4 objectives×16 目标先验×2 sticky=1,024 条分数；512 条规则结果；12 条 Race 展开；1 条前缀键。

| 对照 | 完全相同 | 已解释的既有修复差异 | 无解释差异 |
|---|---:|---:|---:|
| 旧 Go v5 包 → 当前实现 | 1,435 | 122 | 0 |
| `61db4db` → 当前实现 | 1,435 | 122 | 0 |
| 上次交付 `16230ff` → 当前实现 | 1,556 | 1 | 0 |

三组各有一条前缀亲和键变化。旧键只包含盐和文本前缀。当前键还会区分消息角色、工具定义和工具选择，避免同文不同调用结构共享亲和记录。差分程序根据固定输入分别推导两个版本的键，只有两端的键和启用状态都符合预期，才记录为已解释。修改其他输入或计算结果仍会报错。

121 条差异是同一根因的展开，不是 121 个缺陷：旧版漏读嵌套 Responses 文本，一条 features 记录变化，并影响 120 条质量不为零时的复杂度加分。脚本只允许指定案例与精确公式 `0.12 × complexity_delta × quality`（含浮点容差）的变化，不忽略任意差异。这个文本修复已存在于上次交付，不是本次新做 121 项修复。

v5 不具备后来的 required keyword 硬过滤，所以对 v5 比较只对照共享的软规则；新的硬规则由本次/现有回归测试单独保证。所有 raw JSON、差异及运行日志放在各输出目录，最终运行版本与环境见 local 的测试报告。

## 3. 本次补充的回归

| 测试 | 证明范围 |
|---|---|
| `TestAlgorithmRequestFeatureParity` | Chat/Responses 图像、JSON、工具、中文复杂度在静态/在线路径一致。 |
| `TestAlgorithmCanonicalGenerationCaps` | 协议 cap 和 json.Number 不丢失；不把解析等同费用计算。 |
| `TestLegacyStaticScoreFormulaParity` | 旧公式保真基线：4 个 objective，legacy 静态分数等于共享 legacy 公式，Components 可加总；不再描述生产评分。 |
| `TestTwoStageModelVotesCollapseAccountReplicas` | 账号副本折叠为一次 Model 投票；计划上界覆盖全部物理部署。 |
| `TestTwoStageHardFiltersExcludeInfeasibleModels` | 工具/context/output 硬筛选排除不可行 Model 并给出原因。 |
| `TestTwoStagePoolScopeNotEscaped` | model_pool 候选越界被编译拒绝；合法 Pool 只包含成员部署。 |
| `TestTwoStageHighestPriorityTierHitsHTTP` | 最高可用 priority 层获得实际 HTTP 命中。 |
| `TestTwoStageFullCapacityReselectsSameTier` / `TestTwoStageLocalLeaseRejectionReselects` | 满载与本地租约拒绝都在获准范围内重选，不死等、不假失败。 |
| `TestTwoStageRetryableFailureFallsToNextModel` / `TestTwoStageNonRetryableFailureStops` | retryable 进入下一 Model；非 retryable 停止且租约账目吻合。 |
| `TestTwoStageAllDeploymentsExhaustedSendsZeroHTTP` | 全部部署不可用时零上游派发。 |
| `TestTwoStageReplayableOrdering` | 同输入/观测/seed 排序可重放；容量变化只改实际派发。 |
| `TestTwoStageStreamFailoverBeforeCommit` / `TestTwoStageStreamWriterCommitted` | 提交前可换部署；提交后 writer 固定。 |
| `TestTwoStageResponsesSinglePlanExecution` | Responses 只执行一份 Smart 计划；原生/shim 由实际部署决定。 |
| `TestTwoStageCanceledContextSendsZeroHTTP` | 取消后零 HTTP、零租约泄漏。 |
| `TestAlgorithmRequiredRuleAndFallbackExplanation` | 必选关键词与 fallback 不参与主评分的说明正确。 |
| `TestAlgorithmStaticOrderMatchesColdExecution` | 相同输入/空观测下顺序一致，不改原请求。 |
| `TestAlgorithmResponsesJudgeSeesInput` | 路由 Judge 能读取 Responses instructions/input。 |
| `TestAlgorithmStaticPlanDoesNotCallConfiguredJudge` | 即使配置 Judge，StaticPlan 仍零上游调用。 |
| `TestAlgorithmCascadePrimaryOnlyOnce` | 显式 primary 与 candidates 重复时不额外调用；不改变采样 flow 的重复语义。 |
| `TestDesignDocumentedRoutes` | 严格配置 + direct/auto/十 MoV/四 Race 共16路的规划与模拟 HTTP 执行。 |

这些断言证明已写的条件，不是穷尽所有输入。级联去重是本次有意修正的执行差异，不在上述评分探针范围内，单独用回归与提交说明记录。

2026-09-08 的 `algorithm_correctness_test.go` 另覆盖七类反例：请求 objective 覆盖（header/body与静态计划）、自动升级的流式/原生状态可行性、模型 context/output 筛选、取消与本地拒绝的健康归因、Judge 无效置信度、Race 格式错误200、固定尺度在加入被支配候选前后的稳定性。`go test -run '^TestCorrectness' -count=1 ./...` 是对应的局部回归入口。固定尺度是显式新版本；旧差分只能证明默认 v3 未被顺手改动，不能证明新公式质量更好。

2026-09-11 的 `review_regression_test.go` 覆盖禁用备选账号后的 Direct/Auto 执行与显式覆盖拒绝、Auto 模式与多模型策略组合、MoV 中间调用的计数/健康样本、慢速 JSON 上传及 keep-alive、MoA Responses 输入错误分类。入口为 `go test -run '^TestReviewFix' -count=1 ./...`。这是当前激活/失败处理和观测遗漏的修补，不新增算法版本、不改变评分公式或调用预算，也不补造尚未实现的完整设计目标。

## 4. 文档本身也要可检查

`scripts/check-docs.sh` 递归检查新手册链接与 examples JSON；`scripts/check-design-docs.py` 检查原稿副本字节摘要、能力清单状态/任务引用、关键代码路径、十类 MoV/四类 Race 示例齐全。能力清单的 `rows` 必须为非空数组，JSON 与第 9 章对照表的 ID 集合、状态必须一致，两侧 ID 不得重复。`scripts/check-docs.sh` 同时执行 `scripts/test_check_design_docs.py`，防止空清单、漏项或状态漂移被误判为通过。历史原稿保持原样，旧相对路径可能引用原资料包外层，因此不把其历史链接当成当前公开链接检查。

这只能检查结构一致性，不能自动证明公式描述正确。公式仍需要与代码/差分结果逐项对应；阶段设计还需要人工理解和实现测试。

## 5. 本地完整复测

以下命令在当前 checkout 的项目根执行，不需要交付包的 `local/`。先记录 `git rev-parse HEAD` 和 `git status --short`；工作区有改动时，提交 SHA 不能单独代表本次被测源码。

```bash
unset UPDATE_GOLDEN
gofmt -l ./*.go
scripts/check-docs.sh
go vet ./...
go test -count=1 ./...
go test -race -count=3 -shuffle=on ./...
make build
./dist/xrouter -version
scripts/smoke-local.sh
python3 scripts/smoke-design.py
```

除了 Go 测试内的 httptest，上述 `smoke-design.py` 会实际启动编译后二进制与独立 Python mock，检查文档中的 18 个 HTTP 样例（16 Chat、1 Responses、1 Admin plan）。这仍是本地模拟，不是正式上游验收。

报告逐项列出本次实际执行结果；未重跑的检查单列历史记录，不写成“本次全部通过”。本地验证、当前 HEAD 的远端 CI、Release/产物、部署与真实 provider/UAT 分开汇报。A-00～A-09 的完成情况按第 8 章验收条件判断，不以测试全绿或能力行数换算完成率。

完整交付包额外提供 `local/design-20260905/tools/accept-local.sh`，加入三组差分、原稿摘要、Admin/重启演练与本机记录。Golden 默认只比较；缺失预期应失败，不能把修改预期文件作为消除测试失败的默认办法。

## 6. 真实质量与费用评估设计

同一份 holdout 任务集分层覆盖文本改写、抽取 JSON、代码推理、数学、长上下文、工具多轮、图像和有状态 Responses；不能混用只支持文本的 flow 去对比完整多模态原生路径。每个案例记录任务 ID、内容版本、正确性/格式/任务完成标准，不含真实凭据。

至少比较四组：固定便宜模型、固定强模型、上一算法、目标算法。固定服务商/模型版本、生成参数、输出上限、时间窗口；无法完全固定时分组报告。随机策略重复多次，种子和候选顺序可重放；人评时隐藏系统名并打乱答案位置。

| 维度 | 应报告 | 不应替代 |
|---|---|---|
| 任务效果 | 正确率/完成率、结构合法率、盲评胜负与平局、任务分层。 | 用回答长度或 reasoning token 数代替正确性。 |
| 费用 | 全部真实尝试总价、unknown usage 比例、Judge/旁路占比。 | 只算返回给用户的那个模型。 |
| 延迟 | TTFT、完整耗时、p50/p95/p99、超时比例、队列等待。 | 用最大目标先验值冒充端到端 p95。 |
| 稳定性 | 各类归因失败、fallback次数、被取消但已计费调用。 | 所有非200合并成“模型差”。 |
| 路由 | 候选范围、选模/选部署、激活率、弃权率、变体比例。 | 只展示成功案例或一个平均分。 |

对相同题的差异做配对统计，报告样本量和置信区间；样本很小只写观察，不宣称显著改进。质量/成本/时延画 Pareto 比较而不是先主观选权重再得一个漂亮总分。任务难度分布改变要独立分组。

## 7. 故障注入与性能实验

模拟上游应能注入 network timeout、429+Retry-After、5xx、不可重试4xx、坏JSON、流首包后断开、慢尾部、全候选退化、缺usage。验证不会越过请求预算或在流已提交后拼接别的模型。

单独基准编译、纯计划、语义扫描、P2C选择、调度争用、扇出峰值内存和配置切换时请求延迟；不要把本地 mock 的毫秒响应当成真实 provider 时延。

本次没有运行真实 provider 质量实验、目标平台原生运行、Docker daemon 构建或远端 GitHub CI。原交付的运行记录继续保留，本次记录单独存放，不覆盖以前结果或沿用旧数字冒充新测试。
