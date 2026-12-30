# 08｜历史实施计划与验收标准

[返回目录](README.md) · [能力对照](09_COMPATIBILITY_MATRIX.md)

## 1. 原计划起点

本章保留编写计划时的任务依赖、未满足项和验收要求。查询对应版本已经接入的能力时，请看[当前实施状态](../IMPLEMENTATION_STATUS.md)。

本次完成：澄清当前算法、保留原目标、统一静态/在线特征与评分、补足 Admin 解释、修复 Responses Judge 输入、级联重复 primary、提供可运行模拟样例和旧版差分工具。**不是完成了下表所有任务。**

2026-09-08 后续正确性修复补充：Auto 协议可行性、模型限额的保守筛选、objective 覆盖、取消/本地拒绝的健康归因、Judge 零置信度弃权与 Race 响应格式检查；另提供显式 `fixed_scale_v1`，默认旧评分仍保留。这些局部修复由 `algorithm_correctness_test.go` 验证，**不把 A-01～A-09 标为完成**，也没有实施现有配置的评分迁移。

下一阶段按依赖实施，不先重写全部目录、引入新数据库或新运行后台。保留旧算法路径可对照，但只保留一个正在执行的配置解释体系，不再让 CLI/Panel/在线各算各的。

```text
A-00 本次一致性与文档完成
     │
A-01 编译与 Model 层 ── A-02 部署与观测 ── A-03 探测与激活
     │                         │                    │
     └────────────── A-07 真实请求预算 ──────────────┘
                                │
               A-04 拆分/汇总 ─ A-05 选择/一致性 ─ A-06 审查/串行/升级
                                │
                         A-08 Race/流式/旁路
                                │
                         A-09 Panel/评价/发布演练
```

A-07 的预算接口需要先确定，完整 flow 再接入；可以先实现基础账本再扩展全部功能，不必等每个算法都做完。

## 2. 任务逐项说明

### A-00｜静态解释与当前算法一致（本次完成）

涉及 `auto.go`、`planner.go`、`judge.go`、`admin.go`、`main.go`、`mov.go` 及新测试。条件：同一特征/空动态证据下的评分相同；required keyword 和 fallback 说明正确；plan 无 Judge 调用；Responses judge 能看到真实 input；cascade 不重复显式 primary；旧差分中所有差异有明确理由。文档字段解释和示例同步。完整交付的精确运行结果在 local/design-20260905/。

### A-01｜编译和真正的逻辑模型层（待实现完整目标）

输入：六类资源、任务 quality priors、Profile、route scope。修改 `config.go`、`types.go`、`planner.go`、`server.go`，必要时按功能拆出内部文件，不引入空适配层。

产出：不可变 Model/Target/Pool 编译关系、能力 bitset、完整 context/native Responses/output feasibility、task quality vector、算法版本字段和旧配置迁移。一个 Model 的十个账号不能在逻辑选模阶段相当于十票。已有 Auto/静态保守 context/output 筛选仍需补齐 provider/多模态/有状态历史及全部计划节点，不能只返回到 Explain 或把局部检查当成完整证明。

完成测试：同模型多部署不改变逻辑模型先验；context不足必排除；显式 false 能力不被默认覆盖；同名/前缀冲突按版本定义；空/未知 Pool 有明确错误；编译性能与 10/100/1000 候选数据可复现。当前字段已有但尚未接通的能力不计作完成。

### A-02｜部署选择、观测归因与亲和（待实现完整目标）

修改 `scheduler.go`、`metrics.go`、`prefix_cache.go`、`sticky.go`、`provider.go`。产出 Beta 先验可靠性、TTFT/total 分位延迟、单位明确费用、最高可用 priority tier、同层 Weighted P2C、软 sticky、跨 failure_domain fallback。

前缀采用规范化 HMAC 与 weak/strong 分别封顶；不把普通成功升级成强缓存命中。测试必须从实际请求到 upstream ID，不能只测孤立 SelectTarget helper。注入不同账号 429、全层满载、半开并发、相同文本不同工具/scope、缓存普通成功不断重复，观察是否按设计选择。

### A-03｜语义、条件化 Judge 和多模型激活（待实现）

新增/连接样本索引、SemanticEvidence、Judge schema 和 activation profile，不引入必需向量数据库。plan 输出探测计划但零外部调用；preview 只能执行明确允许且有预算的 probe，不调用答题模型。

完成测试：Top-M 公式、低 margin/空输入/Embedding失败弃权、未知候选被拒绝、Judge 校正不越界、always 也受预算约束、稳定 sample 可重放、auto 使用真实候选分差而非另一套复杂度。线下 holdout 数据单独保存，不能用训练样本自证效果。

### A-04｜真正 Map-Reduce 与 Quorum 汇总（待实现完整目标）

修改 `mov.go`、`moa.go` 与 flow compiler。map-reduce 必须有 Planner 的结构化拆分、max_subtasks/max_depth、允许的 specialist policy、总输出限制、唯一 Reducer。synthesize 增加最低成功数、多样性和 wait_policy，不能因二者都并行而合并算法含义。

完成测试：两条子任务分别收到不同输入；非法/过多/递归任务失败；部分必需子任务失败不冒充完整；减少参考仍保留 writer；计划上限与实际调用计数一致。把 `map_reduce_specialists_v1` 继续指向 synthesize 不算完成。

### A-05｜盲评选择与自适应一致性（待实现完整目标）

Judge-select 增加匿名 ID、稳定顺序、rubric、置信度及失败策略。Best-of-N 加 n_min/n_max/batch、确定性 normalizer、提前停和明确最终分歧处理，保留本次之前已实现的多数选原结果。

完成测试：匿名顺序可重放；未成功候选不能获选；n_min 足够一致不继续花费；分歧追加但不超过 n_max；JSON/数值正规化不损失大整数；相同文本一致不是质量结论。语义 normalizer 要额外预算与评估数据，不能静默混入。

### A-06｜多 critic、固定 stage 与三态验证（待实现完整目标）

PCR 增加多维 issues、最低 critic 成功数、确定性合并；serial 用 stage ID 而不是去重 Target ID 表示步骤；verify 明确 pass/fail/abstain、fresh/improve、可组合升级计划且禁止循环。

完成测试：批评失败不当空意见；同一 Target 的两个 stage 不被合并；阶段输出总量有限；verifier 网络失败不通过；fresh 不受旧错答案锚定；最终 writer 与失败返回明确。没有实现所有阶段时不开放任意 stages schema。

### A-07｜真实预算与完整调用上界（待实现完整目标）

在现有调度账本上增加 max probes/background/total、带单位成本 Reserve/Settle、关键路径/剩余 deadline、中间字节上限与明确变体。逐节点数清 native/shim、retry、fallback、Judge/listener/shadow。

完成测试：串行调用不通过 Release 重置累计；1 次 native 失败 + 1 次 shim 成功算 2；未知 usage 不当免费；费用不足不先启动昂贵参考；预算缩减保留 reducer/verifier语义；多 flow 分支上界、queue、取消和配置切换不串账。当前 plan 数值必须一直带范围说明，直到新上界字段真正接通。

### A-08｜Race、流式与旁路（待实现完整目标）

Acceptance/Selection 分离，Guard 类型与 unknown 结果明确，增加 hedged/judge-after-race。只给适合的最终 writer 开流式；stream 首事件后锁定 writer，取消其他尝试。Actor 唯一工具所有者，Observer 不执行工具；background 有独立有限成本/调用数。

完成测试：所有结果不可接受时显式策略；缺 reasoning usage 不伪造通过；工具结果无可见文本仍可正确判断；hedge 阈值前不多调用；流式未选尝试取消释放；shadow 一次、容量不足丢弃、不会改变主结果。仅将 stream=false 检查删掉不算支持流式。

### A-09｜可选 Panel、标准评价和实际部署实验（待实现完整目标）

Panel 作为独立可选服务，管理配置/样本/Prompt/Profile、版本对比与运行观测；Core-alone 保留全部路由能力。接口使用同一编译器，不复制公式。事件可接持久存储，但不把数据库变成请求必经条件。

完成测试：CLI/Admin/Panel 的同输入计划相同，导入导出保留语义，历史版本可重放，评价记录能关联所有尝试。最后补真实 provider、目标平台原生运行、Docker 和远端 CI；未跑的实验明确写“未运行”，不凭交叉编译宣布所有平台可用。

## 3. 每个任务的交付内容

每次提交至少有：改变了哪段当前行为、对应哪项旧目标、配置/算法版本如何迁移、失败例子如何重现、测试命令及实际结果、仍未实现什么。不要用“重构完成”“全部关闭”替代这六个答案。

涉及模型质量的变化，额外提交同一任务集的单模型基准、旧算法、新算法结果，以及所有尝试的总费用/首字/总时长/失败率。以同成本更好、同质量更省或明确 trade-off 汇报，不用一个混合总分掩盖代价。

## 4. 本地 AI 不得作的替换

不得删去旧原稿中的语义、Pool、预算、十类 MoV 或 Race 要求来对齐当前实现；不得把数据结构存在算成链路完成；不得把模拟服务200算成真实模型质量提升；不得自动改写 Golden 来掩盖差异；不得把当前未完成目标的状态统一改成 Done。

需要变更目标本身时，应列出旧要求、新要求、理由与影响交给用户决定，不能夹带在“文档清理”中。
