# ADR-0006｜版本化 Runtime Manifest 与不可变 Snapshot

- 状态：Accepted

## 决策

Panel、CLI 和 Core 通过完整 Runtime Manifest 协作。Core 对 Manifest 严格编译为不可变 Snapshot，并使用原子切换发布。

## 理由

- 防止 Panel 直接修改 Core 在线对象；
- 支持 Validate、Diff、Publish 和 Rollback；
- 单个请求始终使用同一 Revision；
- 静态索引和 Flow 上界可预计算；
- Panel 停止后 Core 继续运行。

## 后果

所有 Decision、Plan、Attempt 和 Evaluation Event 必须记录 Runtime Revision。
