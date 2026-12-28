# 工单流转与通知服务：重构迁移工程题

这是一份完整的 Go 微服务重构迁移题，包含任务说明、初始单体工程、拆分后的参考解、独立验收器和验证日志。

## 目录

- `01_task_spec.md`：迁移目标、服务边界、API 兼容要求和追加需求
- `02_workspace/`：可独立启动的单体初始工程
- `03_reference_solution/`：拆成 `ticket-core` 与 `notify-worker` 的参考解
- `04_verifier/verify.py`：黑盒验收器
- `verification/`：参考解、初始工程和负例的验收日志
- `LICENSES.md`：来源与授权说明

如需直接执行 `./run.sh`，请先在仓库根目录运行 `chmod +x 02_workspace/run.sh 03_reference_solution/run.sh`。
## 启动初始工程

```bash
cd 02_workspace
PORT=8080 DATA_DIR=/tmp/ticket-data bash run.sh
```

## 启动参考解

```bash
cd 03_reference_solution
PORT=8080 NOTIFY_PORT=8081 DATA_DIR=/tmp/ticket-data bash run.sh
```

## 验收

```bash
python3 04_verifier/verify.py --candidate 03_reference_solution --mode migrated
python3 04_verifier/verify.py --candidate 02_workspace --mode initial
```

参考解应通过迁移验收。初始单体应通过基线检查；若用迁移模式检查初始单体，隔离、死信和退避检查应失败。
