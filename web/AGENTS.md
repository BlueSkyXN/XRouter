# Web 开发卡片

本目录包含 React/TypeScript Platform 与 Console，共用 API 客户端及组件。
修改前读 `package.json`、`vite.config.ts`、`src/api.ts`；区别 Platform `/api` 与 Console `/console/api`。

## 边界

- 不在浏览器保存 Core Admin bearer，不使用 localStorage 存凭据；凭据输入不出现在诊断日志或截图。
- 页面权限不是后端授权的替代；托管 Console 不允许修改运行配置。
- 不重新实现 Core 评分、计划、用量推断；缺数据必须显示未知/尚未归集。
- `console/dist/` 和 `../platform/ui/` 为生成产物，不手工编辑或提交。

## 验证

`npm ci --ignore-scripts` 安装锁定依赖（需要网络）；`npm run check` 做类型检查，`npm run build` 构建两个界面。
交互变更要验证真实浏览器的正常、错误、空数据、无权限和窄屏状态；优先使用 Codex Browser 工具。
