# AGENTS.md — Sub2API 后端二开

## 项目边界

- 本仓是 `/home/ubuntu/project/sub2api-custom`，后端在 `backend/`，随二开镜像发布的嵌入式管理前端在 `frontend/`。官方参考仓 `/home/ubuntu/project/sub2api` 仅用于查阅。独立前端和生产静态目录由 `/home/ubuntu/project/sub2api-frontend` 维护，修改该仓前读它的 `AGENTS.md`。
- 各业务统一走开发、测试、验收和推送流程。涉及既有功能时查对应文档；[Seedance 后端开发交接](docs/SEEDANCE_HANDOFF.md) 供维护该功能时查阅，不是发布前置步骤。
- 凭据和生产私有配置由服务端运行配置提供，留在 Git、前端产物、命令参数、日志和工具输出之外。生产发布需用户授权。涉及后端与前端契约时核对两边的正常入口和兼容性。

## Git 与开发验证

- 动手前核对当前分支、基线和未提交改动。`custom` 跟踪私有仓 `origin/custom`；保留提交历史。手动查看官方版本时执行 `git fetch upstream --tags`，以官方正式 Release 的标签为准，不以 `main` 替代正式版。
- 尽量复用官方鉴权、分组、调度、用量和扣费代码。二开改动集中在受影响的功能和接入点，保持其他 API 的行为。提交、状态更新、计费和失败重试应按各自生命周期核对并发与去重。
- Go 版本以 `backend/go.mod` 为准。从 `backend/` 按范围运行 `go test`，全量检查见 `backend/Makefile` 和 `.github/workflows/backend-ci.yml`。实机验收优先用现有 `linkapi-dev`，不额外创建测试部署、临时源码检出或数据库备份；需要清空数据的测试只能用隔离数据库，不能对共用测试库或生产库执行。常规验收模拟上游，付费生成须用户授权。

## 测试环境运维

`ai-dev.xhhyxx.online` 是常设测试环境，部署名 `linkapi-dev`，宿主机目录 `/opt/linkapi-dev`。需要实机验收且环境未运行时，按以下顺序启动现有服务：

```bash
sudo -n systemctl start linkapi-dev-updater.service
sudo -n docker compose --project-directory /opt/linkapi-dev -p linkapi-dev --profile updates \
  -f /opt/linkapi-dev/compose.yml -f /opt/linkapi-dev/updater/state/image.override.yml \
  start --wait --wait-timeout 120
sudo -n systemctl start linkapi-dev-upstream-check.timer
curl -fsS https://ai-dev.xhhyxx.online/health
```

启动沿用原有容器及数据卷；不要省略镜像覆盖文件。例行停机前确认没有更新在途，先停测试定时器和更新代理，再用上述 Compose 参数执行 `stop sub2api`、`stop postgres redis registry`。不要执行 `down -v` 或清理数据卷。日常恢复只 `start`，无需恢复开机自启。所有操作限定于 `linkapi-dev`，不得触碰生产。

## 官方跟版与一键更新

四种跟版情形、镜像打包和宿主机代理配置见 [Docker 二开发版与一键更新](docs/COMPOSE_UPDATES.md)。

1. `custom` 用于开发，`main` 用于生产发版。普通推送和 PR 只跑 CI，二开自行发版须推送带发布说明的 `vX.Y.Z-c.M.N` Tag。以 `main` 为默认分支时，GitHub 跟版每天 `02:29 UTC` 定时触发，也可由管理员手动触发。跟版只用官方正式 Release 标签；无冲突则原子推送 `main` 和里程碑 Tag，冲突或远端分支抢先变化时不写引用。宿主机代理与 GitHub Actions Secret 使用同一个 `LINKAPI_RELEASE_TOKEN`。
2. 发版复用 Tag 所指提交在 `main` 的推送 CI，成功后才构建、验收 ARM64 镜像并发布到 GHCR 和同名 GitHub Release。阻断跟版、发版或安装的失败报红，非阻断告警留在记录中；仅发现官方新版不亮黄点。不要移动已发布 Tag。
3. `linkapi-dev` 自动发现可安装版本并提示黄点，管理员点击「立即更新」才安装。代理按 digest 只重建应用容器，不动 PostgreSQL 或 Redis；健康且版本一致后页面自动刷新，无需再点重启。代理不随应用镜像更新；涉及代理接口改动，确认没有安装在途后先更新测试代理，再走应用发版和安装验收。
4. **待办：首次生产切换并上线 Seedance 2.5。** 本轮开发已交接，`linkapi-dev` 已部署本地测试镜像。下一步按 [首次生产切换清单](docs/COMPOSE_UPDATES.md#首次生产切换待办) 锁定正式发布镜像和独立前端产物，核对验收与回退方案，并确认首发范围和切换窗口。生产发布和切换须获用户明确授权；首次切换不走站内「立即更新」。
