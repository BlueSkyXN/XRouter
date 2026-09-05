# 13｜架构决策索引

- 文档状态：Decision Index
- 目标版本：`xrouter/v1`

本文件记录不应在开发过程中反复摇摆的核心决策。详细理由见 `adr/`。

| ADR | 决策 | 状态 |
|---|---|---|
| ADR-0001 | 产品采用 Core + Panel + CLI，Lab 延后 | Accepted |
| ADR-0002 | 模型选择与具体 Deployment 调度分成两阶段 | Accepted |
| ADR-0003 | 公开保留具名 Flow，内部使用 Typed Plan，不开放任意 DAG | Accepted |
| ADR-0004 | 区分 plan / preview / execute，Planner 保持纯计算 | Accepted |
| ADR-0005 | 首版只提供静态 Typed Extensions，不做动态 Plugin Runtime | Accepted |
| ADR-0006 | 使用版本化 Runtime Manifest，Core 编译不可变 Snapshot | Accepted |
| ADR-0007 | Scheduler 是 Core 必需组件，所有外部调用统一准入 | Accepted |
| ADR-0008 | v1 不长期兼容旧 config.example.json 语义 | Accepted |

## 变更规则

修改 Accepted ADR 必须：

```text
├── 新建替代 ADR
├── 标记旧 ADR 为 Superseded
├── 更新目标架构
├── 更新算法或 Contract 版本
├── 更新 Traceability Matrix
└── 更新 Golden Cases
```

不能只在代码中绕过既有决策。
