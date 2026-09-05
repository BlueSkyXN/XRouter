# ADR-0008｜v1 不长期兼容旧配置语义

- 状态：Accepted

## 决策

`xrouter/v1` 使用新的版本化 Runtime Manifest。旧 `config.example.json` 通过一次性迁移命令转换，不在新 Runtime 中长期维护两套 Schema。

## 理由

- 项目尚未正式发布；
- 当前 RouteConfig 是过宽联合体；
- 长期兼容会污染 Flow、Pool、Model 和 Scheduler 的新边界；
- 一次性迁移比永久兼容层更清晰。

## 后果

发布 v0.1.0 前完成迁移工具和文档；发布后正式承诺 Runtime Manifest v1 的兼容规则。
