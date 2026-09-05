# XRouter 算法与架构变更检查表

## 产品目标

- [ ] 变更仍符合 `00_PRODUCT_NORTH_STAR.md`
- [ ] 没有把 Smart Router 隐式改成默认多模型
- [ ] 没有把 Core 依赖 Panel
- [ ] 没有把 XRouter 扩成任意 DAG / Agent Runtime

## 当前版本追溯

- [ ] 更新 `02_TRACEABILITY_MATRIX.md`
- [ ] 明确当前文件和目标模块
- [ ] 明确是 Bug 修复、重构还是算法版本变化

## 算法

- [ ] 输入和输出已定义
- [ ] 公式或执行拓扑已定义
- [ ] 编译期和请求时计算边界已定义
- [ ] Hard Eligibility 已定义
- [ ] Tie-break 已定义
- [ ] Adjustment 上限已定义
- [ ] Explain 字段已定义

## 执行

- [ ] 最大调用数可计算
- [ ] 最大并行数可计算
- [ ] 中间结果上限可计算
- [ ] 所有调用经过 Scheduler
- [ ] Deadline 和 Cancel 能传播
- [ ] Background 不阻塞 Essential
- [ ] Plan Variant 已验证

## Contract

- [ ] Runtime Manifest 是否需要版本变化
- [ ] Event Schema 是否需要版本变化
- [ ] Admin API 是否保持兼容
- [ ] Secret 不进入 Manifest、Event 或 Explain

## 验证

- [ ] 单元测试
- [ ] Golden Case
- [ ] Flow Contract Test
- [ ] Scheduler Test
- [ ] Protocol Compatibility Test
- [ ] 文档与示例更新
