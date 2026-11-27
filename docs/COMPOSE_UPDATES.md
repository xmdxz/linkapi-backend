# Docker 二开镜像与一键更新

## 打包测试镜像

从后端私有仓库的干净提交构建。版本号用官方基线加二开序号，例如 `0.2.25-custom.1`。脚本核对官方基线标签，沿用根目录 Dockerfile，并把版本、Git 提交及基线写入镜像标签。验收「立即更新」时，直接打开测试容器内嵌的管理界面。

当前生产使用独立的定制前端。切换生产后端时，再安排定制管理端版本面板与新接口同批发布。二开后端要求更新请求携带管理员已查看的清单标识。

新克隆私有仓库时，先添加官方 `upstream` 并执行 `git fetch upstream --tags` 获取基线标签。

```bash
deploy/build-custom-image.sh 0.2.25-custom.1
docker run --rm --entrypoint /app/sub2api \
  ghcr.io/xmdxz/linkapi-backend:0.2.25-custom.1 -version
```

当前账号通过 `sudo -n docker` 操作 Docker 时，用 `LINKAPI_DOCKER_SUDO=1 deploy/build-custom-image.sh 0.2.25-custom.1`，版本检查同样使用 `sudo -n docker run`。

测试运行时指定新的 Compose 项目名、容器名、端口和数据库目录。复制一份部署配置到独立目录，核对 Compose 中固定的 `container_name`、持久卷和端口，避免与在用实例重名。首次启动测试镜像时，Compose 可直接引用上面的本地标签。

GitHub Actions 的 **Custom Docker image** 自动构建 ARM64 候选镜像。工作流跑更新与网关回归、隔离容器启动和 NewAPI Seedance 模拟验收，通过后推送至 GHCR，并在运行产物中输出带 digest 的 `release.candidate.json`。候选清单需经目标环境验收，再登记到该环境的更新代理。手动打包可选择架构和版本，选择 `publish_candidate` 才会推送手动构建。

## 安装宿主机更新代理

在 `backend/` 执行 `go build -o /tmp/linkapi-compose-updater ./cmd/compose-updater`。测试和生产各自使用独立的代理配置、状态目录、Compose 项目和清单。以下是准备启用时要安装的文件，生产启用由发布流程安排。

| 文件 | 用途 |
| --- | --- |
| `linkapi-compose-updater` → `/usr/local/sbin/linkapi-compose-updater` | 从仓库构建的宿主机程序 |
| [systemd 单元](../deploy/linkapi-compose-updater.service) → `/etc/systemd/system/linkapi-compose-updater.service` | 启动和恢复代理 |
| [tmpfiles 模板](../deploy/linkapi-updater.tmpfiles.conf) → `/etc/tmpfiles.d/linkapi-updater.conf` | 启动 Docker 前准备 socket 挂载目录 |
| [代理配置示例](../deploy/compose-updater.config.example.json) → `/etc/linkapi-updater/config.json` | 指定实际 Compose 项目、文件顺序、环境文件、镜像仓库及健康检查端口 |
| [Compose 覆盖文件](../deploy/compose-updater.override.yml) | 只给应用容器挂载代理 socket 所在的子目录 |

配置和发布清单只给宿主机管理员写权限。代理默认由 root 启动，通过 Docker CLI 管理指定 Compose 项目。容器通过 Unix socket 提交更新请求，socket 目录的组 ID 对应容器内 Sub2API 的 GID（默认 `1000`）。私有镜像仓库的登录通过宿主机运行代理时使用的 Docker 凭据配置，清单只保存镜像引用。

复制覆盖文件后，把它放在代理的 `compose_files` 列表最后。运行 `systemd-tmpfiles --create /etc/tmpfiles.d/linkapi-updater.conf` 准备目录，再按部署流程启用代理。首次切换到支持代理的二开镜像，走既有 Docker 发布流程，并使用同样的 Compose 文件列表、环境文件和项目名，确保更新 API 能看到 socket 且 `/health` 能返回当前版本。

启用代理后，它生成的 `<state_dir>/image.override.yml` 优先于其他 Compose 文件。之后手动操作服务时也应把它作为最后一个 `-f` 文件，避免重新应用原来的镜像标签。代理只执行当前 Compose 项目的 `up -d --no-deps --no-build --pull never --wait sub2api`，确认进程已启动后核对该容器的镜像 ID 和 `/health`。运行中的 Seedance 任务仍从原 Redis 恢复。

## 跟进官方正式版

**Custom Docker image** 每天检查官方正式发布，在 GitHub runner 的临时检出中预演将标签合入 `custom`。有冲突时保留预检报告并停止打包。预检通过且基线更新时自动构建组合镜像，并附带包含临时合并提交的 `candidate-source.bundle`。恢复该提交需要本地先有报告对应的 `custom` 提交和官方标签。**Check official Sub2API releases** 可单独手动运行预检。前端可用版本仍由每个环境的发布清单决定。

若要在管理端显示官方跟版进度，在宿主机安装 [检查脚本](../deploy/check-upstream-release.py)、[服务](../deploy/linkapi-upstream-check.service) 和 [定时器](../deploy/linkapi-upstream-check.timer)。服务的运行账号需能读取后端检出及获取私有仓库的 `origin/custom`。在环境文件中设置 `LINKAPI_SOURCE_REPO`，并将更新代理的 `upstream_check_path` 指向生成的报告。脚本只在临时目录中获取发布标签和预演合并。

管理端版本入口用黄色标记已可安装的镜像，用红色标记更新的官方版本存在合并冲突。展开面板可看到冲突版本。如果已有同一官方基线或更新基线的验收镜像，面板提供该镜像。仍可安装以前验收通过的二开更新。网络或检查失败不判为冲突，报告超过 48 小时会停止展示。

仅二开代码有变更时，推送 `custom` 即触发候选构建。工作流使用该提交已包含的最新官方正式标签作为基线，按同一工作流的运行编号和重试次数分配 `custom.N`。自动编号从十万以上开始，避开之前的手动编号。手动发布仍需选用大于当前运行版本的版本号。验收后把镜像 digest 登记到目标环境的清单，页面才会提示可更新。

## 提供可更新版本

先验证镜像启动、既有 API、Seedance 在途任务和账务。跨基线版本有数据库迁移时，在副本上验证迁移并准备回退。把验收通过的候选清单原子替换到配置的 `manifest_path`。清单格式如下，示例 digest 和提交需替换为实际值。

```json
{
  "version": "0.2.25-custom.2",
  "upstream_version": "v0.2.25",
  "commit": "0000000000000000000000000000000000000000",
  "image": "ghcr.io/xmdxz/linkapi-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000",
  "published_at": "2026-11-27T00:00:00Z",
  "notes": "本次更新内容"
}
```

管理员打开版本面板可看到已批准的新版本，点击「立即更新」授权该份清单。清单在提交或拉取时发生变化，需重新刷新确认。动作先写入宿主机状态目录，应用断开和宿主机代理重启时都可恢复。宿主机确认更新成功、浏览器核对运行版本后，管理端自动重新加载页面。失败和回退结果会留在版本面板。代理未配置时此二开构建的在线更新入口停用。

如果应用未能重连，宿主机管理员可以查阅 `<state_dir>/operation.json`，其中记录了阶段、结果和切换前镜像。

代理在切换前保留当前运行的镜像。更新失败时，仅当清单包含 `"rollback_from": "0.2.25-custom.1"` 且它与切换前的实际版本一致，代理才会自动切回并验证旧容器。该字段由部署者在确认上一镜像可使用迁移后的数据库后填写。其他失败留给部署者依据备份和迁移方案处理。
