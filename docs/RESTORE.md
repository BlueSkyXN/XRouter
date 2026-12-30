# Core 与 Platform 成套备份和回迁

适用于一台 Core 与一台 Platform 配对的托管部署。Core 的完整状态目录和 Platform 的 SQLite 快照要来自同一次停写。只恢复其中一侧，可能让归集游标指向已回收的日志，或让服务引用的版本与实际运行版本不一致。

## 在全新临时目录复现

在 macOS 或 Linux 的源码根目录执行以下命令。需要两套 Go 模块的构建依赖，以及带 `sqlite3` 的 Python 3。依赖已缓存时可设置 `GOPROXY=off`。

```sh
make build build-platform
python3 scripts/smoke-restore.py
```

脚本不接收路径或连接参数。它在回环地址启动两个 API 制品、管理中继和模拟上游，生成临时账号、两个凭据版本和应用 Key。脚本只向自己创建的子进程发送信号，退出时清理临时目录。不要用 Python 的 `-O` 选项运行。

| 检查点 | 预期结果 |
|---|---|
| 备份前 | 一次已知消耗和一次已归集的中断。第三次尝试的开始事件已确认，Platform 在流中退出。Core 将失败终态写入序号 6，Platform 的持久游标和 Core 的 ACK 均为 5。 |
| 回迁前 | SQLite backup 读取已提交的 WAL，快照通过完整性和外键检查。脚本将原临时路径移开，核对新目录文件清单与摘要。 |
| 启动 Core 后 | 活动版本、前驱、producer 和第 6 条记录与备份前相同。演练先拒绝游标为 2 的早期快照，再选用游标为 5 的配套快照。 |
| 启动 Platform 后 | 只补齐缺少的终态，再轮询时仍为 3 次尝试。两个发布回执与 Core 一致，应用、组织时区和已归集记录保留。 |
| 调用和回滚后 | 用原应用 Key 各调用一次当前版本和回滚版本，模拟上游分别核对凭据。最终共 5 次尝试、10 条事件、21 个已知 Token、2 次未知。未知明细的总量仍为 SQL `NULL`。 |
| 校验和发布旧草稿 | 恢复到草稿对应的运行基线后，用原稿 ID 和版本校验、发布。Core 从新状态目录解析凭据版本。原稿、已固定的服务和校验摘要保持不变。错误版本与缺失引用仍被拒绝。 |

同目录的进程强杀、ACK 丢失、日志容量和退出排空另见 [原有故障演练](TESTING_AND_CI.md#platform--console-product-gate)。临时数据演练不涉及真实模型、远端存储、物理掉电或跨版本升级。

## 如何准备一套可恢复的备份

1. 暂停新请求和管理写入，等待在途请求结束。记录两份制品的版本、Core 的活动和前驱 revision、producer、ACK、日志末序号，以及 Platform 的发布记录、持久游标、组织时区和同一月份范围的用量。先停止 Platform，再停止 Core，确认进程已退出。故障停机时保留现场，用实际快照重新核对进度。
2. 将启动配置和整个 `server.state_dir` 作为同一批次保存。保留 `state.json`、`revisions/`、`operations/`、`secrets/` 和 `calls/` 中实际存在的全部文件，包括历史版本、取消墓碑、日志状态和分段。运行配置导出缺少这些文件，不能单独用于恢复。
3. 用支持 SQLite backup 的工具把 `PLATFORM_DB` 保存为独立快照。若有未合并的 WAL，工具需要同时访问主库和原有 WAL，直接取主库会遗漏已提交事务。检查快照的 `PRAGMA integrity_check` 仅返回 `ok`，`PRAGMA foreign_key_check` 无返回行。
4. 保存备份批次、文件清单及校验和。用独立受控渠道保管与该批次匹配的主密钥、签名密钥、管理及服务身份配置。配置只保存凭据引用。部署所需的变量和用途见 [Platform 启动说明](PLATFORM.md#core-侧配置)。

## 新目录启动与验收

1. 保留原件和备份，另建一套工作副本，核对文件清单和校验和。目录已存在就换新路径。只在工作副本的启动配置中改 `server.state_dir`，将 `PLATFORM_DB` 指向新库。使用匹配的制品和密钥，初次检查期间隔离业务流量和旧实例。不要改写历史 revision JSON。
2. 启动 Core，查询 `GET /admin/v1/runtime/status`。核对 `revision_id`、`previous_revision`、`journal.producer_id`、`acknowledged` 和 `last_sequence`。持久版本按本次启动的目录查找凭据；原文件里的旧路径无需存在。中断恢复可能追加 `interrupted` 终态，需要逐条核对。
3. 在启动 Platform 前，只读检查快照中的 `SELECT producer_id, sequence FROM cursors`。已有归集历史时，producer 应与 Core 一致，且 `acknowledged <= sequence <= last_sequence`。若 SQLite 已提交而 ACK 仍在途中，游标可以领先于 ACK。范围吻合只是必要条件，还应核对备份批次、发布记录和文件摘要。
4. 启动 Platform，检查 `GET /api/releases`、`GET /api/runtime` 和管理员的 `GET /api/usage`。确认发布操作对应 Core 回执，检查归集错误、最后成功轮询和持久游标。等积压补齐，再核对相同月份、应用和服务的已知总量、未知次数、进行中尝试及请求明细。保持无新流量，再过一次成功轮询后总量应稳定。

## 核对失败时

保留原始备份、失败副本和错误记录，停止本次恢复的服务，继续隔离入口。凭据不可用时先核对新目录中的加密版本和独立保存的主密钥。版本摘要不符、回执缺失、producer 变化或游标越界时，重新选择匹配的完整备份，在另一个新目录从头验证。不要手调游标、清空状态、补零、重新派发推理或重复提交待核实的发布。没有匹配备份时，保留未确认范围，按 [运维指引](OPERATIONS.md) 排查后再决定是否恢复流量。
