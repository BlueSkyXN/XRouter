# XRouter v1 Design 文档地图

## 目标

这组文档解决四个问题：

```text
当前程序到底是什么
目标程序到底要变成什么
算法如何在实现前标准化
如何从 main@61db4db 分阶段迁移
```

## 文档清单

| 编号 | 文档 | 主要用途 |
|---:|---|---|
| 00 | `00_PRODUCT_NORTH_STAR.md` | 固定项目目标、价值和非目标 |
| 01 | `01_CURRENT_BASELINE_61DB4DB.md` | 固定当前版本真实能力、结构和缺口 |
| 02 | `02_TRACEABILITY_MATRIX.md` | 将原始目标、当前文件、目标模块和测试对应起来 |
| 03 | `03_TARGET_ARCHITECTURE.md` | 描述 Core、Panel、CLI、Contract 和 Runtime 主链 |
| 04 | `04_DOMAIN_MODEL.md` | 固定 Provider、Model、Target、Pool、Route 等术语 |
| 05 | `05_ALGORITHM_STANDARD.md` | 固定路由、评分、Probe、Fallback、MoV 激活算法 |
| 06 | `06_PRECOMPUTE_STANDARD.md` | 固定配置编译、静态预计算和运行时计算边界 |
| 07 | `07_FLOW_CONTRACTS.md` | 固定十类 MoV 与 Race 的输入、输出、失败语义 |
| 08 | `08_SCHEDULER_STANDARD.md` | 固定队列、预算、并发、优先级和 Plan 降级 |
| 09 | `09_RUNTIME_CONTRACTS.md` | 固定 Runtime Manifest、Admin API 和 Event Schema |
| 10 | `10_CORE_PANEL_CLI_EXTENSIONS.md` | 固定产品组件和扩展边界 |
| 11 | `11_MIGRATION_PLAN.md` | 从当前文件到目标模块的分阶段路线 |
| 12 | `12_TEST_AND_GOLDEN_STANDARD.md` | 固定算法回归、兼容性和性能测试方法 |
| 13 | `13_DECISION_LOG.md` | 汇总不可轻易反复改变的架构决策 |

## 文档维护规则

### 当前事实与目标设计分开

涉及当前版本的描述必须注明：

```text
baseline: main@61db4db
```

涉及目标状态的描述必须使用：

```text
target: xrouter/v1
```

禁止把“目标设计”写成“当前已经实现”。

### 算法必须版本化

```text
正确：expected_utility_v1
正确：parallel_synthesize_v1
正确：reasoning_boundary_guard_v1

不推荐：smart
不推荐：new_router
不推荐：best_algorithm
```

当输入、输出、公式或失败语义发生不兼容变化时，新建版本，不在原 ID 下静默改变。

### 每项算法变更必须同时更新

```text
算法规范
├── 输入字段
├── 公式或执行拓扑
├── 默认参数
├── Explain 输出
├── Golden Case
└── 迁移影响
```

### 预计算与在线计算必须分开

任何新算法都要明确：

```text
哪些内容在配置编译时完成
哪些内容在每个请求中计算
哪些内容需要外部 Probe
哪些内容在执行完成后更新
```

### Panel 不复制算法

Panel 只编辑、预览和发布；真实计算必须调用 Core 的相同 Kernel 或 Admin API。
