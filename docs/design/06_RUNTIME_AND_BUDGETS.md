# 06｜配置编译、运行状态、预算与调度

[返回目录](README.md) · [预计算原标准](reference/v1-design/06_PRECOMPUTE_STANDARD.md) · [调度原标准](reference/v1-design/08_SCHEDULER_STANDARD.md)

## 1. 三种运行模式不能混用

| 模式 | 完整设计语义 | 当前行为 |
|---|---|---|
| plan | 使用配置和指定观测推演，零外部调用。 | 静态入口默认使用空观测，不调用 Judge 或 Shadow。 |
| preview | 只做允许的证据探测，不生成最终答案。 | CLI `preview` 是静态计划的别名。Admin `POST /admin/v1/preview` 在适用的 Auto 路由上最多执行一次获准的 Judge 探测。 |
| execute | 正常调度与调用，返回最终结果，按结果更新运行统计。 | 已有实际路径，但没有完整目标版共用图执行器。 |

Admin Preview 可能消耗上游额度。若 Judge 停用、不满足触发条件或预算不足，保留基础排名。需要完全离线推演时使用 Plan。

## 2. 编译时工作与请求时工作

```text
原始配置 + 样本/Prompt/Profile 版本
                │
         strict decode / canonicalize
                │
     引用、候选范围、能力、Flow 配置检查
                │
  route 索引 / bitset / model-pool-target / 权重 / Prompt
                │
      semantic 索引 / failure-domain 矩阵
                │
      typed templates / bounds / variants
                │
       不可变 compiled runtime revision
                │
                ▼
请求：一次 Analyze → 一份观测快照 → 一次计划 → 执行
```

当前已有 strict decoder、资源解析、捕获凭据、客户端与运行视图、部分 typed plans。完整 exact/prefix 编译索引、能力 bitset、语义索引、故障相关矩阵、所有 flow 的预算证明与变体预生成尚未全部接入。不要把一个 `Resolve()` 调用统称为所有预计算完成。

权重在完整目标算法编译时检查有限数值、范围、和及尺度，预生成 task quality vector。当前兼容路径不自动归一化旧权重。Prompt 模板、规则匹配器、provider client 可重复使用；不能每个请求重新读取全部配置和建立新连接池。

## 3. 版本及失效规则

| 变化 | 必须重建/失效的内容 |
|---|---|
| Route/候选/能力 | dispatch、可行候选、plan templates、能力索引。 |
| 评分 profile/价率单位 | 权重、尺度、成本估计、排序/预算计划。 |
| Embedding 模型/维度/样本 | 标准化向量及 semantic index revision。 |
| Prompt/工具 Schema/稳定前缀定义 | prompt revision 和相关缓存亲和键。 |
| Account 地址/协议/凭据 | endpoint/client 视图；相同 manifest 可刷新凭据但不虚构前驱版本。 |
| 流程拓扑/失败语义 | flow 版本、上界、变体、相关 Golden。 |

统计计数和已获得 lease 不能因为 apply 就清零；变更不适用的统计身份要迁移/隔离，但仍在执行的旧请求必须能结算。

## 4. 当前 RuntimeState 发布

```text
apply → 解析/编译 → 写 revision 与 current pointer → 原子切换
                             失败：不切换
旧请求 ─────继续使用已固定的 RuntimeState
新请求 ─────读取新 RuntimeState
rollback ───按有效前驱切换并保留恢复关系
```

当前已修正保存成功后才切换、expected revision 冲突、重启恢复、同版本更新不制造假前驱等问题。Admin 独立 listener 与公共请求服务分开；这属于确定的运行行为，不代表完整 Panel 或多实例一致性系统已经存在。

## 5. 两层额度：整请求与上游调用

**Request Admission** 控制同时处理多少外部请求及等待；**Upstream Scheduler** 控制一个请求产生多少真实上游调用及各层并发。一个请求并行发五个模型，消耗一个请求位置、五个上游位置，不可只设置 HTTP 入口并发。

当前构造默认：请求并发 100、等待数 50、等待超时 5000ms；上游总并发 200、单请求累计 maxCalls 默认 32。Account/Target 的 max_inflight 与账号 RPM/TPM 从当前配置应用。部分默认值是内部构造参数，**不是所有值都有公开配置键**。

```text
RequestAdmission.Acquire
           │
     创建 requestBudget
           │
       计划及各 flow
           │
每次尝试 AcquireLease：request/global/provider/account/target
           │
     HTTP → settle usage → release once
           │
      主请求结束（有限背景工作可仍保留同账本）
```

累计 calls 与同时 inflight 分开：Release 只还并发位，不把已发生调用从累计账本减掉；否则串行重试可以无限绕过 maxCalls。流式请求从连接开始到结束占用上游 lease，不仅计算一次首包。

## 6. 当前有的与完整目标没有的

| 项目 | 当前 | 完整目标 |
|---|---|---|
| 全局/账号/目标并发 | 已共用调用入口；不同类等待/拒绝。 | 多级预算与明确有界队列、公平性、等待原因。 |
| 请求累计调用 | 已计累计，不因结束释放回总预算。 | 由 request/route/profile 取最严格 envelope，合并全部子计划界限。 |
| RPM/TPM | 账号固定窗口，先预留 token，已知 usage 后结算。 | 更完整 Retry-After、动态降容、模型/协议 token 估计来源。 |
| 金额预算 | 没有真实货币账本；计划价率不是费用。 | Reserve→Call→Settle，未知用量保守处理。 |
| 时间预算 | context/各处 timeout。 | 剩余时间分配、关键路径预计、排队及 stream idle timeout。 |
| 中间内容 | 有单个请求/上游 body cap。 | 每请求总中间字节与 token cap，扇出总和也有限。 |
| 选择部署 | 有健康/选择 helper。 | Model Pool 内最高层 Weighted P2C 必须接入实际调用。 |
| 熔断恢复 | 冷却与健康统计。 | 半开只允许受控单探针，避免并发全部试探。 |
| 跨实例 | 本进程内状态。 | 真正需要时可选共享额度；默认不能宣称全局。 |

当前 essential 可能等待，上游位置不足时 enhancement/background 可立即拒绝；这不是实现了带抢占与公平优先级的完整队列。listener 当前使用 essential，与目标“默认不影响主响应”也不同。

## 7. 完整 Budget Envelope

```text
max_foreground_calls / max_background_calls / max_total_calls
max_parallel
max_estimated_cost / max_reserved_cost（明确币种与价率单位）
deadline / max_queue_wait / stream_idle_timeout
max_intermediate_bytes / max_intermediate_tokens
max_retries_per_node / max_probe_calls
```

可由系统默认、调用者范围、Route/Policy 与请求提出的更严格值组合；请求不能主动扩大上限。即使前台与背景单独记账，总费用仍要受约束，不能靠把工作标记 background 逃逸。

**成本预留**：启动前为该调用保守估计并预留，实际 usage 返回后用实际消费替换。失败或取消不等于免费；供应商无 usage 时记录 unknown/估算策略，不默认退回全部。native 请求失败后改走 Chat shim 是两次真实尝试，必须累计两次。

**截止时间**：子 context=min(请求剩余、节点 timeout、provider timeout)，队列等待也计入。剩余时间不足以完成 final writer 时，先选预定义变体或失败，不先花光参考预算再发现不能汇总。

**中间空间**：n 个参考每个最多 B，实际可同时占 nB；单响应 64MiB 限额并不能证明整请求总内存有限。Compiler 估计扇出总量，Executor 对累计空间计数，超过时按确定策略截断/降级/失败，同时保留截断说明。

## 8. 计划上界怎么算

```text
串行：C = Σ C_i           延迟界 = Σ 节点超时 + 排队界
并行：C = Σ C_i           延迟界 = 按并发批次及依赖图计算
条件：C = 条件前共同部分 + max(各互斥分支 C)
重试：C = 节点次数 × 每节点最大尝试（含允许的协议二次尝试）
旁路：另计背景界，并合并到总界
```

以三个 reference + reducer 为例：不重试时核心逻辑 4 次；加一次 Router Judge、最多两次 reducer fallback、两个 shadows，则最大可达真实调用至少需要按 `1+3+1+2+2=9` 计算；若任意节点还允许 native→shim，继续增加相应尝试界限。不能拿核心 `max_calls=4` 当“本请求最多付费四次”。

当前 `TypedPlan.MaxCalls` 及 `EstCost/EstLatency` 还没有满足这些完整定义，本次增加 bound_scope/estimate_basis 明示。后续采用新字段 actual_attempt_bound、cost_estimate_with_units、critical_path_estimate，并保留旧字段迁移期，避免客户端静默误读。

## 9. 计划变体与调度行为

Flow Compiler 显式生成 full/reduced/single_strong/single_fast。调度器只选预算和协议可行的已编译变体，不擅自删除 critic、verifier、reducer 或改变唯一工具负责人。

不同变体的质量承诺不相同：single_strong 不应标成“已完成多参考一致性”。返回解释包含计划变体、选择原因、原目标与实际调用数；预算无法支持任何合法 variant 时明确失败。

## 10. 事件、解释与 Panel

当前有有界事件 sink 与丢弃计数，不等于所有 decision/plan/evaluation 都完整持久化。完整事件应包含 runtime revision、algorithm/flow version、request/attempt/result ID、实际角色、耗时、用量、归因、选择或拒绝原因；不默认存整段用户文本。

Panel 是可选配置编辑、版本对比、样本/评价管理和观察入口；Core 不依赖 Panel 在线才能路由。CLI、Admin 和 Panel 应调用同一编译与应用语义，不能各自复制一套 resolve/score 算法。原 v1 设计中的样本、Prompt、能力合约和可选扩展继续保留在参考区及任务 A-09，不能用“暂时没有 UI”删掉。

## 11. 需要实际测量的性能

分开测量编译时间/峰值内存、plan CPU、观察快照读取、Acquire 等待、端到端 TTFT/p95/p99、扇出峰值内存、取消后残留调用。使用 10/100/1000 候选、不同参考数量与配置切换频率，不把上游模型耗时算作路由 CPU。

未运行的性能实验不填虚构数字；目标数据结构先满足确定性和可解释性，再根据测量决定是否需要前缀 trie、向量 ANN、数据库或共享调度服务。
