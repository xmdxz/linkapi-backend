# AGENTS.md — Sub2API 后端二开

## 项目边界

- 本仓 `/home/ubuntu/project/sub2api-custom` 的后端在 `backend/`，随二开镜像发布的内嵌前端在 `frontend/`。官方参考仓 `/home/ubuntu/project/sub2api` 仅用于查阅。
- 独立前端仓在 `/home/ubuntu/project/sub2api-frontend`，开发源码在 `frontend-dev/`，nginx 生产静态目录在 `frontend/dist/`。修改该仓前读它的 `AGENTS.md`，按独立仓的流程验证、提交和发布。
- 无限画布源码在独立仓 `/home/ubuntu/project/infinite-canvas`，Web 入口在 `apps/web/`，工作台在 `packages/workbench/`，模型调用脚本在 `packages/model-runtime/`。控制台的 `workbench/` 静态目录是构建产物，不直接修改。画布仓 `main` 跟踪自有 `origin/main`（`xmdxz/infinite-canvas`）；官方参考远端为 `upstream`（`basketikun/infinite-canvas`），使用 `git fetch upstream --tags` 获取更新，核对后再合入本地二开分支，不向 `upstream` 推送。修改前读画布仓的 `AGENTS.md`，部署见[无限画布集成说明](docs/CANVAS_INTEGRATION.md)。
- 后续二开统一将后端、内嵌前端和独立前端纳入影响评估。功能涉及页面、权限或 API 契约时，同步受影响的前端实现。需要联调时，在同一测试后端验证两套前端的入口和兼容性。发版时记录后端镜像和独立前端产物的对应关系、发布顺序及回退方式。
- 凭据和生产私有配置由服务端运行配置提供，留在 Git、前端产物、命令参数、日志和工具输出之外。生产发布需用户授权。维护 Seedance 时查阅[开发交接](docs/SEEDANCE_HANDOFF.md)。

## Git 与开发验证

- 动手前核对当前分支、基线和未提交改动。`custom` 跟踪私有仓 `origin/custom`；保留提交历史。手动查看官方版本时执行 `git fetch upstream --tags`，以官方正式 Release 的标签为准，不以 `main` 替代正式版。
- 尽量复用官方鉴权、分组、调度、用量和扣费代码。二开改动集中在受影响的功能和接入点，保持其他 API 的行为。提交、状态更新、计费和失败重试应按各自生命周期核对并发与去重。
- Go 版本以 `backend/go.mod` 为准。从 `backend/` 按改动范围运行 `go test`，全量检查见 `backend/Makefile` 和 `.github/workflows/backend-ci.yml`。
- 常规手动发版在合并后构建 `linkapi-dev:latest`，构建成功即可为同一提交打 Tag，无需启动测试容器或实机验收。GitHub Actions 负责分支 CI 和正式 ARM64 镜像冒烟，发布后等待生产版本面板提示黄点。
- 有明确实机验证需求时复用现有 `linkapi-dev`，沿用现有工作区与数据卷。需要清空数据的测试只能使用隔离数据库。验收模拟上游，付费生成须用户授权。

## 测试环境运维

- `linkapi-dev` 的应用、更新代理和测试静态产物不保留升级前备份；部署沿用现有测试数据卷，不清空测试数据。生产备份与官方回退容器不受此规则影响。

### Docker 资源保护

- 宿主机的常规构建统一使用 `linkapi-dev:latest`。除用户明确提出特殊要求外，禁止在宿主机创建其他镜像或新容器。实机验收复用现有 `linkapi-dev` 的应用、PostgreSQL 和 Redis 三个容器及其数据卷。
- 官方回退容器 `sub2api`（ID `1297ccc877ce`）保持停止并原样保留。严禁启动、重建、删除该容器，严禁删除、重打标签或替换其官方镜像 `weishaw/sub2api:latest`（镜像 ID `sha256:905baf250580…`）。
- 禁止停止、删除或手动重建生产的 `linkapi`、`sub2api-postgres`、`sub2api-redis`，禁止删除或替换其镜像。经用户授权的正式应用更新只走生产版本面板的更新流程。禁止对宿主机运行全局 Docker 清理命令。
- 本项目固定保留七个容器：上述三个生产容器、一个已停止的官方回退容器和三个开发容器。生产和测试可共用 PostgreSQL、Redis 镜像。清理前检查运行中和已停止的容器及生产回退引用，按名称或镜像 ID 精确操作。

`ai-dev.xhhyxx.online` 是常设测试环境，部署名 `linkapi-dev`，宿主机目录 `/opt/linkapi-dev`。nginx 从独立前端仓的 `frontend-dev/dist/` 提供页面和静态资源，API 与 `/health` 代理至测试后端 `127.0.0.1:8081`。按独立前端仓流程更新测试产物。需要核对内嵌前端时可直接访问测试后端。测试代理使用本地清单，GitHub Release 自动发现和跟版预检定时器均停用。需要实机验收且环境未运行时，按以下顺序启动现有服务。

```bash
sudo -n systemctl start linkapi-dev-updater.service
sudo -n docker compose --project-directory /opt/linkapi-dev -p linkapi-dev \
  -f /opt/linkapi-dev/compose.yml -f /opt/linkapi-dev/updater/state/image.override.yml \
  start --wait --wait-timeout 120 postgres redis sub2api
curl -fsS https://ai-dev.xhhyxx.online/health
```

启动沿用原有容器及数据卷，并保留镜像覆盖文件。例行停机前确认没有更新在途，先停测试更新代理，再用上述 Compose 参数执行 `stop sub2api`、`stop postgres redis`。例行恢复使用 `start`，所有测试操作限定于 `linkapi-dev`。

## 生产备份保留

- 涉及多个组件的生产发布只保留上一套已验证、可联合回滚的生产恢复点：后端正式版本及镜像 digest、独立控制台与画布静态快照、配套 Nginx 配置（包括引用的片段）。记录版本对应关系，不按各组件的文件时间分别选取。未变更的组件可复用经核对的配置；回滚后端前须确认数据库迁移兼容性。
- 仅更新独立前端且不改动后端、画布或 Nginx 时，只备份本次发布涉及的独立前端静态产物。备份不包含同一站点根目录下的画布文件；不重做或清理现有联合恢复点，不连带备份其他组件。
- 发布前备份到站点根目录之外，新版通过验收且确认没有更新在途后，再按明确路径清理被替代的旧部署快照和重复配置。清理不影响当前线上文件、Git 历史、正式 Tag 和 Release、更新代理运行状态或审计记录；不使用全局 Docker 清理命令。
- 生产数据库备份、首次正式切换恢复资料以及上文保护的官方回退容器和镜像不受「只留上一套」规则限制。其他环境、其他服务和用途不明的备份不随生产发布清理。

## 官方跟版与一键更新

四种跟版情形、镜像打包和宿主机代理配置见 [Docker 二开发版与一键更新](docs/COMPOSE_UPDATES.md)。

1. `custom` 用于开发，`main` 用于生产发版。普通推送和 PR 只跑 CI，二开自行发版须推送带发布说明的 `vX.Y.Z-c.M.N` Tag。以 `main` 为默认分支时，GitHub 跟版每天 `02:29 UTC` 定时触发，也可由管理员手动触发。跟版只用官方正式 Release 标签；无冲突则原子推送 `main` 和里程碑 Tag，冲突或远端分支抢先变化时不写引用。宿主机代理与 GitHub Actions Secret 使用同一个 `LINKAPI_RELEASE_TOKEN`。
2. 发版复用 Tag 所指提交在 `main` 的推送 CI，成功后才构建、验收 ARM64 镜像并发布到 GHCR 和同名 GitHub Release。阻断跟版、发版或安装的失败报红，非阻断告警留在记录中；仅发现官方新版不亮黄点。不要移动已发布 Tag。
3. 生产 `linkapi` 自动发现可安装版本并提示黄点，管理员点击「立即更新」后才按 digest 重建应用容器。PostgreSQL 和 Redis 继续运行。健康检查与目标版本一致后页面自动刷新。宿主机代理单独部署，涉及代理接口时先确认没有安装在途，再按代理和应用的兼容顺序更新。
4. 生产部署、独立前端交付和回退见[生产运行与回退](docs/COMPOSE_UPDATES.md#生产运行与回退)。Seedance 2.5 已上线，用户对接见 [Seedance API 文档](docs/seedance-user-api.md)。
