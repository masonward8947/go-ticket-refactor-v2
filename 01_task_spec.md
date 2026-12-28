# Go 微服务重构迁移题：工单流转与通知服务

## 背景

`02_workspace/` 是一个可独立启动的单体 Go 服务，负责虚构的内部工单流转。通知回调目前在状态变更请求里同步执行，下游回调变慢时，工单写入也会被拖住。

请把它迁移成两个相互解耦的服务：

- `ticket-core`：继续对外提供工单 API。
- `notify-worker`：独立进程，负责异步投递状态变更回调。

迁移后必须保留既有外部 API 契约和历史数据，并完成下面这一轮追加需求。

## 初始系统已经具备的行为

- 创建工单：`POST /v1/tickets`
- 按 `Idempotency-Key` 防重
- 查询工单列表和单个工单
- 状态机：`open -> in_progress -> resolved -> closed`
- 非法流转返回 409
- 状态变更后向工单上的 `webhook_url` 发送回调
- 查询某个工单的审计记录：`GET /v1/tickets/{id}/audit`
- 启动时载入 `data/seed.json` 中的历史工单和审计记录

## 外部 API 契约

服务监听环境变量 `PORT`，默认 `8080`。数据目录由 `DATA_DIR` 指定，默认 `data`。

| 方法 | 路径 | 成功结果 |
| --- | --- | --- |
| GET | `/healthz` | 200，`{"status":"ok"}` |
| POST | `/v1/tickets` | 新建返回 201；相同幂等键再次提交返回 200 和原工单 |
| GET | `/v1/tickets` | 200，`{"tickets":[...]}` |
| GET | `/v1/tickets/{id}` | 200，工单对象；不存在返回 404 |
| POST | `/v1/tickets/{id}/transition` | 合法流转返回 200；非法流转返回 409 |
| GET | `/v1/tickets/{id}/audit` | 200，`{"events":[...]}` |

创建请求体：

```json
{"title":"三楼打印机卡纸","webhook_url":"http://127.0.0.1:9/callback"}
```

`title` 必填。`webhook_url` 可空。请求头 `Idempotency-Key` 可选。

工单对象字段：`id`、`title`、`status`、`webhook_url`、`created_at`、`updated_at`。

流转请求体：

```json
{"to":"in_progress"}
```

回调为 HTTP POST，JSON 至少包含 `event_id`、`ticket_id`、`from`、`to`、`occurred_at`。

历史种子包含：

- `tkt_seed_001`，状态 `open`
- `tkt_seed_002`，状态 `in_progress`
- `tkt_seed_003`，状态 `resolved`

迁移后这些记录及其状态必须仍能通过列表接口读到。重启后已写入的数据也不能丢。

## 服务边界

- 工单创建、查询、状态流转和审计由 `ticket-core` 负责。
- 回调投递由独立进程 `notify-worker` 负责。
- 两者通过持久化的本地队列通信。队列记录使用版本字段，参考实现使用 `schema_version: 1`。
- 下游回调超时或通知进程退出时，工单写入和状态变更仍须成功，并且要在 1.2 秒内返回。
- 通知进程需要监听 `NOTIFY_PORT`，并提供 `GET /internal/v1/health`，便于确认它是独立进程。验收会结束这个监听进程，再检查工单 API 是否仍可写入。

## 追加需求

1. 回调失败后按指数退避重试。参考实现的间隔约为 200ms、400ms、800ms。
2. 连续失败达到上限后进入死信队列。提供查询接口：
   - `GET /v1/notifications/dead-letters` 返回 `{"dead_letters":[...]}`
   - 每条至少包含 `event_id` 和 `ticket_id`
3. 提供死信重试：`POST /v1/notifications/dead-letters/{event_id}/retry`。重试成功后，该事件不再留在死信列表中。
4. 收到 `SIGTERM` 后优雅停机：停止接收新的请求，把当时已经到期的待投递通知送出，然后退出。尚未到期的退避任务可以留在持久化队列里。

## 提交方式

在解答根目录提供可执行的 `run.sh`。验收器会设置 `PORT`、`DATA_DIR`、`NOTIFY_PORT`，然后执行 `bash run.sh`。

`run.sh` 应启动迁移后的全部服务，并在收到 `SIGTERM` 时把信号转给这些服务。

不要求沿用参考解的目录名或内部包结构。验收只检查外部行为和进程隔离。

## 验收

```bash
python3 04_verifier/verify.py --candidate <你的解答目录> --mode migrated
```

查看初始单体的基线行为：

```bash
python3 04_verifier/verify.py --candidate 02_workspace --mode initial
```

通过条件：外部 API 回归兼容、历史数据无损、下游超时不影响工单写入、通知进程可独立退出、失败回调指数退避并进入可查询的死信队列、死信可重试、`SIGTERM` 后到期通知不丢失。

未拆分、丢失种子数据、或只返回固定内容的实现不能通过。
