# 01｜基线、术语与整体结构

[返回目录](README.md)

## 1. “以前的旧版本”不是单一文件

本次包中有三种不同性质的历史材料，不能互相替代。

| 基线 | 内容 | 本次用途 |
|---|---|---|
| `local/xrouter-v5-go/` | 较早的独立 Go 源码包 | 比较已经做出的特征提取、评分、规则、Race 展开及前缀键。 |
| Git `61db4db` | 原上传工作树之前的正式 Go 基线 | 对照重构前正式实现，区分原有行为和后来修复。 |
| Git `16230ff` | 上一次完整交付 | 保证本次文档与规划修正不无意改变既有在线评分行为。 |
| [v3 长篇策略稿](../strategy/XROUTER_STRATEGY_DESIGN_FULL.md) | 产品与多模型策略思路 | 保留原动机、策略广度和解释要求。 |
| [v1 最新目标稿](reference/XROUTER_V1_LATEST_TARGET_DESIGN.md)、[v1 标准集](reference/v1-design/README.md) | 完整目标，不代表所有内容已经落地 | 对照两阶段路由、预计算、调度、预算、十类 MoV、四类 Race、Panel/CLI 等要求。 |

`v3 / v5 / v1` 是这些材料自己的命名，不是可直接比较的发布顺序。目标稿中有较复杂的设计，代码包中有实际运行的简化实现；本次把两者分别保留。原稿副本的字节摘要见 [来源清单](reference/SOURCES.json)，用于确认没有遗漏或重写原要求。

## 2. 六类资源的分工

| 资源 | 回答的问题 | 当前连接关系 | 容易误解之处 |
|---|---|---|---|
| Provider | 用哪种上游接口？ | 声明协议/适配器类型。 | 声明一个适配器名称，不代表所有厂商原生 API 已实现。 |
| Account | 从哪个地址、凭据和额度访问？ | Provider + base URL + credential reference + 限额。 | 不等于逻辑模型；账号失败不应自动认定模型质量低。 |
| Model | 模型能做什么、先验如何？ | 能力、上下文、质量、可靠性、时延先验。 | 声明 context 或质量向量不等于已参与所有路由筛选。 |
| Target | 一次请求最终发往哪里？ | Model + Account + upstream model + 协议/能力覆盖。 | 当前自动路由主要直接比较 Target。 |
| Pool | 哪些部署可替换？ | 有配置对象及设计定义。 | 当前还不是完整执行中的两阶段部署池选择器。 |
| Route | 客户端 model ID 代表什么策略？ | direct / auto / moa / mov / passthrough。 | Route ID 是入口，不必等于上游模型名称。 |

例子：逻辑 Model `writer` 可以有 `writer-a` 和 `writer-b` 两个 Target，各自绑定不同 Account。完整目标先判断要不要用 `writer`，再选可用部署；当前自动路由可能把这两个 Target 和其他模型的 Target 一起评分。

## 3. 当前请求主路径

```text
客户端 Chat / Responses
          │
          ▼
固定读取本次 RuntimeState ──► 请求准入
          │
          ▼
解析 model、请求控制参数、协议内容
          │
          ▼
统一 resolver ──► 固定直连 / 显式 passthrough
          │
          ├────► auto：激活判断 → 候选筛选/评分 → 选定目标序列
          │
          └────► MoA / MoV / Race：显式策略函数
                              │
                              ▼
                     上游调用调度 Acquire
                              │
                     HTTP 调用 / 流式传输
                              │
                     用量结算 → Release
                              │
                   最终结果 + 可选 listener / shadow
```

Direct/Auto 使用已经选出的目标序列编译 TypedPlan 后执行，不再通过另一套公式覆盖 Judge 的结果。多模型策略仍由 `moa.go`、`mov.go`、`race.go` 的显式函数执行；它们共用上游调用入口，但并没有全部迁移为通用图执行器。

## 4. 当前代码阅读地图

| 文件 | 重点入口 | 看什么 |
|---|---|---|
| `router.go` | resolver、`materializeRouteDecision` | 入口优先级、显式候选和 fallback 的实际序列。 |
| `auto.go` | `analyzeRequest`、`routeCandidates`、`sharedScoreBreakdown` | 当前特征、硬条件、打分及排序。 |
| `planner.go` | `StaticPlan`、`PurePlanner`、计划编译方法 | 无上游调用的说明，以及核心流程节点；不是完整账单预测。 |
| `judge.go` | `buildJudgeRouterBody`、Judge 路由调用 | Judge 输入、候选约束、失败后的空证据。 |
| `prefix_cache.go`、`metrics.go`、`sticky.go` | Prefix BK、Sticky/Metrics | 当前动态修正。 |
| `moa.go`、`mov.go`、`race.go` | 显式 flow 函数 | 实际分支、采样、汇总、选择和升级。 |
| `scheduler.go`、`provider.go` | Acquire/Release、`callTargetWithLease` | 真正发出 HTTP 前的累计调用数与并发额度。 |
| `server.go`、`manifest.go`、`admin.go` | 状态发布、应用与回滚 | 请求固定旧快照，新请求读取新快照。 |
| `responses.go` | 请求/响应转换 | 哪些 Responses 内容可转换，哪些必须拒绝。 |

函数名叫 `ModelRouting` 或 `DeploymentRouting` 不足以证明完成两阶段选模；必须追到实际候选类型、被调用位置和最终 HTTP Target。当前部分沿用的类型名保留为兼容接口，本手册以实际数据含义解释。

## 5. 什么不能为了“简单”而删掉

完整目标继续包括语义证据、任务质量向量、不确定性、Model/Pool/Target 分离、跨故障域备用、条件化多模型、四种计划裁减、费用与时间预算、十类 MoV、四类 Race，以及可选独立 Panel。实现可分阶段，目标不可在没有用户决定的情况下改成“只做加权转发”。

同时不增加一个可由外部任意提交的 DAG 编程语言。既定 flow 编译成内部有类型计划，与允许用户编写任意循环/递归图，是两回事。Core 应能独立完成完整路由，不要求运行数据库、Panel 或一个永远在线的控制后台。

## 6. 版本冲突如何处理

当前 resolver 的公开兼容性与旧 v1 目标的“Route 与内部 Target 同名即拒绝”并不完全一致。当前保留已公开 Target 直连及 exact route 优先行为；完整 v1 的编译冲突规则需要显式迁移方案，不能偷偷改顺序。类似地，当前价格单位是每 1K token，旧目标公式按每 1M token 写；两者需显式换算，不是随手替换分母。

本手册将完整目标分为“原要求保持”和“为了执行而补充的定义”。补充项只能消除歧义，不得降低旧目标：例如区分真实上游尝试数和计划节点数、明确多数样本一致不等于正确、明确边界数字不是模型退化的科学证据。
