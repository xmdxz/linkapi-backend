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

镜像打包、宿主机代理和清单格式见 [Docker 二开镜像与一键更新](docs/COMPOSE_UPDATES.md)。

1. 普通推送和 PR 只跑 CI。定时跟版检查官方正式 Release；配置 GitHub Actions Secret `LINKAPI_RELEASE_TOKEN` 后，无冲突时自动合入 `custom` 并推送里程碑 Tag。宿主机代理以同名变量使用同一令牌读取二开发布及触发跟版。冲突不推送，不用官方 `main` 代替发布标签。
2. 二开正式版本为带发布说明的 `vX.Y.Z-c.M.N`。Tag 复用同一提交在 `custom` 的推送 CI，等待成功后才构建、验收 ARM64 镜像并发布 GHCR 和同名 GitHub Release。阻断失败报红，非阻断告警不挡发版。不要移动已发布 Tag。
3. `linkapi-dev` 自动发现可安装版本并提示黄点，管理员点击「立即更新」才安装。代理按 digest 只重建应用容器，不动 PostgreSQL 或 Redis；健康且版本一致后页面自动刷新，无需再点重启。代理本身是独立的宿主机服务，不随应用镜像更新。
4. 不得擅自切换生产。生产首次接入二开镜像和后续发布须获授权；验收时核对在途任务、官方与二开迁移及回退兼容性，按需安排生产备份。现有官方二进制更新不能用于切换二开镜像。
