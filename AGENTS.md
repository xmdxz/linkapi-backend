# AGENTS.md — Sub2API 后端二开

## 项目边界

- 本仓 `/home/ubuntu/project/sub2api-custom` 的后端在 `backend/`，随二开镜像发布的内嵌前端在 `frontend/`。官方参考仓 `/home/ubuntu/project/sub2api` 仅用于查阅。
- 独立前端仓在 `/home/ubuntu/project/sub2api-frontend`，开发源码在 `frontend-dev/`，nginx 生产静态目录在 `frontend/dist/`。修改该仓前读它的 `AGENTS.md`，按独立仓的流程验证、提交和发布。
- 后续二开统一将后端、内嵌前端和独立前端纳入影响评估。功能涉及页面、权限或 API 契约时，同步受影响的前端实现，在同一测试后端验证两套前端的正常入口和兼容性。发版时记录后端镜像和独立前端产物的对应关系、发布顺序及回退方式。
- 凭据和生产私有配置由服务端运行配置提供，留在 Git、前端产物、命令参数、日志和工具输出之外。生产发布需用户授权。维护 Seedance 时查阅[开发交接](docs/SEEDANCE_HANDOFF.md)。

## Git 与开发验证

- 动手前核对当前分支、基线和未提交改动。`custom` 跟踪私有仓 `origin/custom`；保留提交历史。手动查看官方版本时执行 `git fetch upstream --tags`，以官方正式 Release 的标签为准，不以 `main` 替代正式版。
- 尽量复用官方鉴权、分组、调度、用量和扣费代码。二开改动集中在受影响的功能和接入点，保持其他 API 的行为。提交、状态更新、计费和失败重试应按各自生命周期核对并发与去重。
- Go 版本以 `backend/go.mod` 为准。从 `backend/` 按范围运行 `go test`，全量检查见 `backend/Makefile` 和 `.github/workflows/backend-ci.yml`。实机验收优先用现有 `linkapi-dev`，不额外创建测试部署、临时源码检出或数据库备份；需要清空数据的测试只能用隔离数据库，不能对共用测试库或生产库执行。常规验收模拟上游，付费生成须用户授权。

## 测试环境运维

`ai-dev.xhhyxx.online` 是常设测试环境，部署名 `linkapi-dev`，宿主机目录 `/opt/linkapi-dev`。默认由测试后端提供内嵌前端。独立前端按其仓库的预览流程接入同一测试后端，验收结束后恢复测试域名路由。测试代理使用本地清单，GitHub Release 自动发现和跟版预检定时器均停用。需要实机验收且环境未运行时，按以下顺序启动现有服务。

```bash
sudo -n systemctl start linkapi-dev-updater.service
sudo -n docker compose --project-directory /opt/linkapi-dev -p linkapi-dev --profile updates \
  -f /opt/linkapi-dev/compose.yml -f /opt/linkapi-dev/updater/state/image.override.yml \
  start --wait --wait-timeout 120
curl -fsS https://ai-dev.xhhyxx.online/health
```

启动沿用原有容器及数据卷，并保留镜像覆盖文件。例行停机前确认没有更新在途，先停测试更新代理，再用上述 Compose 参数执行 `stop sub2api`、`stop postgres redis registry`。不要执行 `down -v` 或清理数据卷。例行恢复使用 `start`，所有测试操作限定于 `linkapi-dev`。

## 官方跟版与一键更新

四种跟版情形、镜像打包和宿主机代理配置见 [Docker 二开发版与一键更新](docs/COMPOSE_UPDATES.md)。

1. `custom` 用于开发，`main` 用于生产发版。普通推送和 PR 只跑 CI，二开自行发版须推送带发布说明的 `vX.Y.Z-c.M.N` Tag。以 `main` 为默认分支时，GitHub 跟版每天 `02:29 UTC` 定时触发，也可由管理员手动触发。跟版只用官方正式 Release 标签；无冲突则原子推送 `main` 和里程碑 Tag，冲突或远端分支抢先变化时不写引用。宿主机代理与 GitHub Actions Secret 使用同一个 `LINKAPI_RELEASE_TOKEN`。
2. 发版复用 Tag 所指提交在 `main` 的推送 CI，成功后才构建、验收 ARM64 镜像并发布到 GHCR 和同名 GitHub Release。阻断跟版、发版或安装的失败报红，非阻断告警留在记录中；仅发现官方新版不亮黄点。不要移动已发布 Tag。
3. 生产 `linkapi` 自动发现可安装版本并提示黄点，管理员点击「立即更新」后才按 digest 重建应用容器。PostgreSQL 和 Redis 继续运行。健康检查与目标版本一致后页面自动刷新。宿主机代理单独部署，涉及代理接口时先确认没有安装在途，再按代理和应用的兼容顺序更新。
4. 生产部署、独立前端交付和回退见[生产运行与回退](docs/COMPOSE_UPDATES.md#生产运行与回退)。Seedance 2.5 已上线，用户对接见 [Seedance API 文档](docs/seedance-user-api.md)。
