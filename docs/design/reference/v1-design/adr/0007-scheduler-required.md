# ADR-0007｜Scheduler 是 Core 必需组件

- 状态：Accepted

## 决策

所有外部模型、Embedding、Judge、Verifier、Reference、Reducer、Race 和 Shadow 调用都必须经过统一 Scheduler。

## 理由

当前 MoA、Race 和 Shadow 各自控制并发，无法形成全局调用、费用和内存上限。XRouter 的多模型能力必须建立在统一调度之上。

## 后果

- Flow 不能自行发 HTTP 或创建无界 goroutine；
- Background 使用独立容量；
- 每个 Plan 有 Budget Envelope；
- Scheduler 可以选择已验证的 Plan Variant。
