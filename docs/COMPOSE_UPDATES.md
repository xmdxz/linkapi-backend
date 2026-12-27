# Docker 二开发版与一键更新

分组质量调度的上线顺序、上游凭据与回退方式见[分组质量调度](QUALITY_SCHEDULING.md)。

## 开发和官方跟版

私有仓以 `custom` 开发、`main` 发版，默认分支为 `main`。普通分支推送和 PR 只跑 CI。生产修复和官方跟版结果应合回 `custom`。常规手动发版在打 Tag 前验证测试镜像可构建，集成测试和正式镜像冒烟由 GitHub Actions 在隔离容器执行。

**Check official Sub2API releases** 在私有仓 `main` 上每天 `02:29 UTC` 定时触发，也可手动运行。它以官方正式 Release 标签为跟版来源。标签对应的提交已在私有仓 `main` 时跳过合并和打 Tag。

| 情况 | 处理 |
| --- | --- |
| ① 官方发新版本，跟版成功 | GitHub runner 合入官方标签，原子推送 `main` 和带发布说明的里程碑 Tag。只有官方基线变化时，沿用上一里程碑的 `c.M.N`。合并成功不等于发版成功，仍需等待发版流水线通过。 |
| ② 官方发新版本，跟版冲突或失败 | 失败时工作流不写入分支或 Tag。查看「发版记录」对应步骤。并发推送或临时故障可重跑。代码冲突需人工解决，并按[正式里程碑](#正式里程碑)构建后给合并提交打 Tag。若官方标签已被人工合入，重跑定时工作流不会补打 Tag。 |
| ③ 官方未发新版本，仅二开更新 | 按开发流程推送 `custom`。决定发版时，将变更合入 `main`，按[正式里程碑](#正式里程碑)构建并打 Tag，保留官方基线并递增二开号。 |
| ④ 官方与二开都有更新 | 跟版以远端 `main` 为基线，未合入 `main` 的改动不参与。已合入但未发布的二开改动随官方基线一起发版并将 `N` 加一。若远端分支抢先推进，原子推送失败，从新分支头重跑。 |

只维护一个仅授权此私有仓的 fine-grained PAT，统一命名为 `LINKAPI_RELEASE_TOKEN`。同一个值分别配置在宿主机更新代理的 `EnvironmentFile` 和私有仓 **Settings → Secrets and variables → Actions → Repository secrets**：宿主机读取二开 Release 和 Actions 记录、触发跟版，GitHub runner 用它推送合并和 Tag；两端不共享运行环境，轮换时须同步更新。权限为 **Contents: Read and write**、**Actions: Read and write**；跟版需要推送 `.github/workflows/` 变更时还需 **Workflows: Read and write**。令牌所属账号须有权更新 `main` 和创建二开 Tag，仓库规则仍生效。不能用内置 `GITHUB_TOKEN` 代替，因为其 Git 推送不会触发后续分支 CI 或 Tag 发版。

无论手动还是自动打 Tag，发版都要等同一提交的 CI 和镜像验收通过。打 Tag 后若阻断步骤失败，不会为失败版本提供黄点，也不会自动回滚 `main` 或移动 Tag；需要改代码时用新 Tag，仅临时 CI 或发布基础设施故障可重跑原有未发布任务。

宿主机预检为可选功能。启用 [预检定时器](../deploy/linkapi-upstream-check.timer) 后，每天 `02:40 UTC` 加最多 10 分钟随机延迟生成报告，供管理端展示。部署 [检查脚本](../deploy/check-upstream-release.py) 和 [服务](../deploy/linkapi-upstream-check.service) 时，服务账号需能读取本仓及私有仓 `origin/main`。设置 `LINKAPI_SOURCE_REPO`，并将代理的 `upstream_check_path` 指向预检报告。48 小时前的报告不展示。

「检查更新」并行查询官方和二开 Release，只提示官方新版，不触发合并。面板有官方跟版提示时，管理员可另行确认「触发官方跟版」，宿主机代理用 `LINKAPI_RELEASE_TOKEN` 请求 GitHub 运行同一定时工作流；也可直接从 GitHub 手动运行。版本面板分别显示官方与二开发布说明。配置了 `release_source` 时，没有待安装版本仍可查看当前二开里程碑，旧测试版本则链接到二开 Release 列表；私有仓页面需登录有权限的 GitHub 账号。只有发现可安装的二开版本才提示黄点，必须点「立即更新」才会安装。

## 正式里程碑

正式标签为 `vX.Y.Z-c.M.N`。前半段是官方基线，后半段是延续的二开版本。跟随官方基线但未改二开功能时，可保留 `c.M.N`；二开有变更时按里程碑递增。先比较官方基线，再数值比较二开号。历史 `-custom.N` 测试标签不参与正式版本发现。

手动发版时，先完成合并并提交。以待发版提交为当前工作区，在仓库根目录构建固定的测试镜像。构建成功即可给同一提交打 Tag，无需启动测试容器或实机验收。发布说明应包含新增、修复和升级注意事项，最多 8192 字节。

```bash
RELEASE_COMMIT=$(git rev-parse HEAD)
docker buildx build --load --provenance=false --tag linkapi-dev:latest \
  --build-arg "VERSION=${RELEASE_TAG#v}" --build-arg "COMMIT=$RELEASE_COMMIT" . &&
  git tag -a "$RELEASE_TAG" -F /path/to/release-notes.md "$RELEASE_COMMIT" &&
  git push --atomic origin "$RELEASE_COMMIT:refs/heads/main" "refs/tags/$RELEASE_TAG"
```

执行前设置 `RELEASE_TAG` 并确认工作区干净。需要 sudo 时，使用 `sudo -n docker`。

**Custom Docker release** 校验标签、发布说明和官方基线，再核对标签所指的同一个提交位于 `main` 的历史中且在 `main` 推送触发的 CI 是否通过。普通分支及 PR 的 CI 不变；发版直接复用该提交的结果，不再重跑 CI。分支和标签可以一起推送；分支 CI 未完成时最多等待约一小时，失败或等不到成功结果就不打包。发版仍构建并启动隔离 ARM64 镜像验证健康及版本。通过后推送 GHCR，并创建同名 GitHub Release：Tag 注释是 Release 正文，`release.arm64.json` 是固定镜像 digest 的清单。应用 API 和镜像保留不带 `v` 的版本字符串，后台按原有展示规则补 `v`，与 Git Tag 一致。失败不发布可发现清单；不要复用或移动已发布标签，修正后用新编号。

## 宿主机发现与安装

宿主机代理由 `backend/cmd/compose-updater` 构建，独立于应用镜像部署，应用升级不会自动更新代理。各环境使用独立的代理配置、状态目录、Compose 项目和清单；生产启用另行授权。

部署涉及代理接口的改动时，先确认没有更新操作在途，再更新该环境的宿主机代理，最后按正常发版与安装流程升级应用镜像。二开发版说明的常驻链接需要这两端都包含相应改动；验收时确认有候选版本和安装完成后都能打开官方与二开说明。

| 文件 | 作用 |
| --- | --- |
| [systemd 单元](../deploy/linkapi-compose-updater.service) | 启动代理并恢复已接受的更新操作 |
| [tmpfiles 模板](../deploy/linkapi-updater.tmpfiles.conf) | 在 Docker 启动前准备 socket 挂载目录 |
| [代理配置示例](../deploy/compose-updater.config.example.json) | 指定环境的 Compose 文件、状态、镜像仓和健康检查端口 |
| [Compose 覆盖文件](../deploy/compose-updater.override.yml) | 只将 socket 所在目录挂载给应用 |

- **自动发现（当前限 ARM64）**：生产配置 `release_source` 和对应的 `image_repository`（例如私有仓 `xmdxz/linkapi-backend` 与 `ghcr.io/xmdxz/linkapi-backend`）。`manifest_path` 放在仅宿主机代理可写的目录，建议使用 `state_dir` 内的新文件。`LINKAPI_RELEASE_TOKEN` 由生产代理的受限 `EnvironmentFile` 提供（`/etc/linkapi-updater/release-discovery.env`）。镜像拉取由宿主机 Docker 独立认证，代理运行身份需有对应的 `read:packages` 权限。两种凭据都只留在宿主机和各自授权的发版系统。
- **人工登记**：不设 `release_source` 时，代理只读本地清单，便于使用专用测试镜像仓或额外做环境批准。验收后将清单原子替换到 `manifest_path`，镜像必须属于该环境配置的仓库。跨仓库切换发现模式前，确认没有更新操作在途。
- **发现不安装**：代理启动时和随后每 15 分钟后台检查正式 Release，并同步 Actions 历史。管理员加载页面或打开版本面板时按需检查，复用一分钟内的结果；手动点击检查更新绕过缓存，不必等后台轮询。并发检查共用同一次查询。跳过草稿、预发布和没有 ARM64 清单的条目。GitHub 查询失败时保留上次已知结果并提示，确认撤回后不再提供该版本。GitHub Actions 不连接宿主机。
- **点击才安装**：出现黄点后，管理员点击「立即更新」才授权该份清单。代理按 digest 拉取镜像，只重建该环境配置的应用服务（生产为 `linkapi`，旧安装默认 `sub2api`），不重建 PostgreSQL 或 Redis。换版前清单变化要重新确认。页面轮询更新操作，确认 `/health` 返回健康且版本等于目标版本后自动刷新，不需要再点击重启，也不使用固定倒计时。

把 Compose 覆盖文件放在 `compose_files` 最后，运行 `systemd-tmpfiles --create /etc/tmpfiles.d/linkapi-updater.conf` 准备目录。socket 目录的组 ID 应匹配应用容器 GID（默认 `1000`）。部署后确认 `/health` 返回版本，管理端可连接更新代理。代理生成的 `<state_dir>/image.override.yml` 优先于其他文件，手动执行 Compose 时也应将其作为最后一个 `-f` 文件。

切换前代理保留当前镜像。失败结果见版本面板或 `<state_dir>/operation.json`。自动发现的通用清单不授权自动回退；人工清单仅在验证数据库兼容、并明确填写与实际旧版本一致的 `rollback_from` 时才允许自动回退。

## 跟版验收

常规跟版在 Actions 核对同一提交的 CI 和正式镜像发布结果，随后等待生产版本面板出现黄点。涉及数据库迁移时，在隔离数据上验证迁移和回退兼容性。涉及更新代理、安装或回退流程本身，或有明确联调需求时，按 [AGENTS.md](../AGENTS.md) 复用现有 `linkapi-dev` 做针对性验证。

## 生产运行与回退

| 环境 | 应用 | 前端与更新 |
| --- | --- | --- |
| 生产 `ai.xhhyxx.online`、`api.xhhyxx.online` | `/opt/linkapi/compose.yml`，项目、服务和容器均为 `linkapi`，nginx 后端为 `127.0.0.1:8080` | nginx 提供独立前端。 `linkapi-updater.service` 发现正式 Release，配置在 `/etc/linkapi-updater/config.json`，状态在 `/var/lib/linkapi-updater`。 |
| 测试 `ai-dev.xhhyxx.online` | `/opt/linkapi-dev/compose.yml`，项目 `linkapi-dev`，应用服务 `sub2api`，测试后端为 `127.0.0.1:8081` | nginx 直接提供独立前端仓 `frontend-dev/dist/` 的构建产物。 `linkapi-dev-updater.service` 使用本地清单，GitHub Release 发现和宿主机跟版预检均停用。 |

### 日常发布

1. 按[正式里程碑](#正式里程碑)发版，等生产版本面板发现该版本。记录目标提交、镜像和对应的独立前端产物。
2. 获授权后，在生产从版本面板安装正式版本，核对健康检查、版本、既有 API 和变更涉及的业务。安装只替换应用容器，沿用生产 PostgreSQL、Redis、网络和持久数据。
3. 独立前端在 `/home/ubuntu/project/sub2api-frontend/frontend-dev/` 开发和构建，由 nginx 从同仓的 `frontend/dist/` 提供。按该仓 `AGENTS.md` 备份前一产物、部署带哈希的资源并原子切换入口，保留旧资源供回退。后端与独立前端的发布顺序以 API 兼容性为准，两边有契约变更时同批验收。
4. 生产的两个域名均应能访问相关 API。Seedance 签名下载路由 `/v1/seedance/download/` 应避免记录查询串。Seedance 的生产实测范围、配置和对账见[开发交接](SEEDANCE_HANDOFF.md#上线与验收)。

### 首次切换记录

生产于 2026-11-30 从官方 `v0.2.26` 切至本地构建的二开 `v0.2.26-c.1.0`，同时发布独立前端，并执行两份管理端更新记录迁移。随后生产通过「立即更新」安装了正式 Release `v0.2.26-c.1.1`，健康检查和版本一致。

切换前的官方容器 `sub2api` 停止后保留。容器可写层包含官方 `v0.2.26` 的实际二进制，重建原始镜像会丢失这个版本。切换备份在 `/opt/linkapi/cutover/`，独立前端发布记录和静态备份在前端仓的 `deploy/backups/linkapi-0.2.26-c.1.0/`。

用户授权回退后，先暂停入口并处理在途任务，再停 `linkapi`、启动保留的 `sub2api`，按发布记录恢复 nginx 和独立前端并验证版本与接口。回退镜像前核对实际迁移兼容性。只有确认恢复点、账务补偿和任务去重方案后，才按授权处理生产数据库恢复。

## 发布与更新记录

宿主机代理可在配置中设置 RFC 3339 UTC 时间 `actions_since`。只同步在该时刻及之后创建的 GitHub Actions 运行；重跑旧运行不会绕过起点。该设置不影响 Release 发现或安装历史，也不删除已经保存的记录。

版本面板仅展示当前运行版本最近一次尝试的摘要。「查询历史」打开管理侧栏的独立记录页并预筛选当前版本。记录按版本及发布、安装尝试分组，普通分支 CI 独立展示。按版本、结果和时间筛选时，服务端先筛选尝试再分页，不会截断已保存的步骤记录。站内 Actions 状态由代理启动时及每 15 分钟的后台循环同步；页面检查更新会查询 Release，但不会强制同步 Actions 历史。即时进度以 GitHub Actions 为准。

流水线按实际是否阻断发版区分失败与提醒，不按检查工具名称判断。允许失败的检查可在后续步骤用 `Advisory: <code>` 将告警标记到记录中（`code` 使用小写字母、数字和下划线，并以字母开头）；即使 GitHub 将该失败归并为成功，站点仍能显示告警。普通分支 CI 失败本身只记为提示；若该提交已打发版 Tag，正式发版任务会因 CI 未通过而失败并标红。原始 CI 日志通过记录链接在 GitHub 查看。

官方跟版在推送 Tag 前失败也会显示红色提示，并在记录的「官方自动跟版」组显示失败步骤及 Actions 链接，此时可能尚无候选版本号。后一次成功的跟版检查清除该工作流的红色提示，历史保留。红色优先于黄点，但不会撤回此前已成功发布、仍可安装的版本。

发现二开 Release 需要 **Contents** 读取权限，发现 CI 历史需要 **Actions** 读取权限。缺少 Actions 权限不阻断版本发现和安装，但无法读取相应 CI 记录或从页面触发跟版。
