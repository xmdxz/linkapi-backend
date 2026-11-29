# Docker 二开发版与一键更新

## 开发和官方跟版

各业务统一走开发、测试、验收、推送。普通分支推送和 PR 只跑 CI，不发布镜像、不产生可安装版本。实机验收复用 `linkapi-dev`（`ai-dev.xhhyxx.online`），启动步骤见 [AGENTS.md](../AGENTS.md)。CI 的集成测试和镜像冒烟使用 runner 上的隔离容器，不连接测试站或生产的数据服务。

**Check official Sub2API releases** 由 GitHub Actions 每天 `02:29 UTC` 定时触发，也可手动运行。它检查官方最新正式 Release，只合入正式标签，不用官方 `main`；若正式标签对应的提交已在 `custom` 中，则不合并、不打 Tag。

| 情况 | 处理 |
| --- | --- |
| ① 官方发新版本，跟版成功 | GitHub runner 合入官方标签，原子推送 `custom` 和带发布说明的里程碑 Tag。只有官方基线变化时，沿用上一里程碑的 `c.M.N`。合并成功不等于发版成功，仍需等待发版流水线通过。 |
| ② 官方发新版本，跟版冲突或失败 | 合并失败，或推送时远端分支已变化、发生标签冲突或令牌无权推送，本次任务不写入分支或 Tag。查看「发版记录」对应步骤；并发推送或临时故障可重跑，真正冲突则人工解决、测试后推送合并提交，再为该提交手动打 Tag。若官方标签已被人工合入，重跑定时工作流不会补打 Tag。 |
| ③ 官方未发新版本，仅二开更新 | 按标准开发、测试、验收流程推送 `custom`，普通推送只跑 CI。决定发版时，在已验收的提交上手动创建并推送带说明的 `vX.Y.Z-c.M.N` Tag，官方基线不变，递增二开号。 |
| ④ 官方与二开都有更新 | 跟版任务以检出的远端 `custom` 为基线。尚未推送的本地改动不参与；已在 `custom`、但未进入上一里程碑且不属于新官方版本的提交，会随官方基线一起发版并将 `N` 加一。若二开推送抢先更新了远端，原子推送失败，从新分支头重跑；若二开变更已经在上一里程碑发布，纯跟版沿用该后缀。冲突按 ② 处理。 |

只维护一个仅授权此私有仓的 fine-grained PAT，统一命名为 `LINKAPI_RELEASE_TOKEN`。同一个值分别配置在宿主机更新代理的 `EnvironmentFile` 和私有仓 **Settings → Secrets and variables → Actions → Repository secrets**：宿主机读取二开 Release 和 Actions 记录、触发跟版，GitHub runner 用它推送合并和 Tag；两端不共享运行环境，轮换时须同步更新。权限为 **Contents: Read and write**、**Actions: Read and write**；跟版需要推送 `.github/workflows/` 变更时还需 **Workflows: Read and write**。令牌所属账号须有权更新 `custom` 和创建二开 Tag，仓库规则仍生效。不能用内置 `GITHUB_TOKEN` 代替，因为其 Git 推送不会触发后续分支 CI 或 Tag 发版。

无论手动还是自动打 Tag，发版都要等同一提交的 CI 和镜像验收通过。打 Tag 后若阻断步骤失败，不会为失败版本提供黄点，也不会自动回滚 `custom` 或移动 Tag；需要改代码时用新 Tag，仅临时 CI 或发布基础设施故障可重跑原有未发布任务。

宿主机 [预检定时器](../deploy/linkapi-upstream-check.timer) 默认每天 `02:40 UTC` 执行，额外随机延迟最多 10 分钟，只生成预检报告，不触发合并或发版。部署 [检查脚本](../deploy/check-upstream-release.py) 和 [服务](../deploy/linkapi-upstream-check.service) 时，服务账号需能读取本仓及私有仓 `origin/custom`；设置 `LINKAPI_SOURCE_REPO`，并将代理的 `upstream_check_path` 指向预检报告。网络失败不算冲突，48 小时前的报告不展示。

「检查更新」并行查询官方和二开 Release，只提示官方新版，不触发合并。面板有官方跟版提示时，管理员可另行确认「触发官方跟版」，宿主机代理用 `LINKAPI_RELEASE_TOKEN` 请求 GitHub 运行同一定时工作流；也可直接从 GitHub 手动运行。版本面板分别显示官方与二开发布说明。配置了 `release_source` 时，没有待安装版本仍可查看当前二开里程碑，旧测试版本则链接到二开 Release 列表；私有仓页面需登录有权限的 GitHub 账号。只有发现可安装的二开版本才提示黄点，必须点「立即更新」才会安装。

## 正式里程碑

正式标签为 `vX.Y.Z-c.M.N`。前半段是官方基线，后半段是延续的二开版本。跟随官方基线但未改二开功能时，可保留 `c.M.N`；二开有变更时按里程碑递增。先比较官方基线，再数值比较二开号。历史 `-custom.N` 测试标签不参与正式版本发现。

先完成将要发版的代码与环境验收；涉及迁移的，先在数据库副本验证升级和回退。然后对**已验收提交**创建带注释标签；说明应包含新增、修复和升级注意事项，最多 8192 字节。例如：

```bash
git tag -a v0.2.26-c.1.0 -F /path/to/release-notes.md <validated-commit>
git push origin refs/tags/v0.2.26-c.1.0
```

**Custom Docker release** 校验标签、发布说明和官方基线，再核对标签所指的同一个提交在 `custom` 推送触发的 CI 是否通过。普通分支及 PR 的 CI 不变；发版直接复用该提交的结果，不再重跑 CI。分支和标签可以一起推送；分支 CI 未完成时最多等待约一小时，失败或等不到成功结果就不打包。发版仍构建并启动隔离 ARM64 镜像验证健康及版本。通过后推送 GHCR，并创建同名 GitHub Release：Tag 注释是 Release 正文，`release.arm64.json` 是固定镜像 digest 的清单。应用 API 和镜像保留不带 `v` 的版本字符串，后台按原有展示规则补 `v`，与 Git Tag 一致。失败不发布可发现清单；不要复用或移动已发布标签，修正后用新编号。

本地可运行 `deploy/build-custom-image.sh 0.2.26-c.1.0`，再用 `deploy/verify-custom-image.sh <local-image> 0.2.26-c.1.0` 做容器冒烟测试；本地构建不会发布 Release。需要通过 `sudo -n docker` 操作 Docker 时，给两个脚本设置 `LINKAPI_DOCKER_SUDO=1`。

## 宿主机发现与安装

宿主机代理由 `backend/cmd/compose-updater` 构建，独立于应用镜像部署，应用升级不会自动更新代理。各环境使用独立的代理配置、状态目录、Compose 项目和清单；生产启用另行授权。

部署涉及代理接口的改动时，先确认没有更新操作在途，再更新该环境的宿主机代理，最后按正常发版与安装流程升级应用镜像。二开发版说明的常驻链接需要这两端都包含相应改动；验收时确认有候选版本和安装完成后都能打开官方与二开说明。

| 文件 | 作用 |
| --- | --- |
| [systemd 单元](../deploy/linkapi-compose-updater.service) | 启动代理并恢复已接受的更新操作 |
| [tmpfiles 模板](../deploy/linkapi-updater.tmpfiles.conf) | 在 Docker 启动前准备 socket 挂载目录 |
| [代理配置示例](../deploy/compose-updater.config.example.json) | 指定环境的 Compose 文件、状态、镜像仓和健康检查端口 |
| [Compose 覆盖文件](../deploy/compose-updater.override.yml) | 只将 socket 所在目录挂载给应用 |

- **自动发现（当前限 ARM64）**：配置 `release_source` 和对应的 `image_repository`（例如私有仓 `xmdxz/linkapi-backend` 与 `ghcr.io/xmdxz/linkapi-backend`）。`manifest_path` 放在仅宿主机代理可写的目录，建议使用 `state_dir` 内的新文件，不复用不同镜像仓库的旧清单。`LINKAPI_RELEASE_TOKEN` 放在宿主机代理受限的 `EnvironmentFile`（模板为 `/etc/linkapi-updater/release-discovery.env`，`linkapi-dev` 为 `/opt/linkapi-dev/updater/release-discovery.env`）。镜像拉取由宿主机 Docker 独立认证，确保代理运行身份拥有对应 `read:packages` 权限；两种凭据都不进应用容器、源码或前端。
- **人工登记**：不设 `release_source` 时，代理只读本地清单，便于使用专用测试镜像仓或额外做环境批准。验收后将清单原子替换到 `manifest_path`，镜像必须属于该环境配置的仓库。跨仓库切换发现模式前，确认没有更新操作在途。
- **发现不安装**：代理启动时和随后每 15 分钟后台检查正式 Release，并同步 Actions 历史。管理员加载页面或打开版本面板时按需检查，复用一分钟内的结果；手动点击检查更新绕过缓存，不必等后台轮询。并发检查共用同一次查询。跳过草稿、预发布和没有 ARM64 清单的条目。GitHub 查询失败时保留上次已知结果并提示，确认撤回后不再提供该版本。GitHub Actions 不连接宿主机。
- **点击才安装**：出现黄点后，管理员点击「立即更新」才授权该份清单。代理按 digest 拉取镜像，只重建该环境的 Compose `sub2api` 服务，不重建 PostgreSQL 或 Redis。换版前清单变化要重新确认。页面轮询更新操作，确认 `/health` 返回健康且版本等于目标版本后自动刷新，不需要再点击重启，也不使用固定倒计时。

把 Compose 覆盖文件放在 `compose_files` 最后，运行 `systemd-tmpfiles --create /etc/tmpfiles.d/linkapi-updater.conf` 准备目录。socket 目录的组 ID 应匹配应用容器 GID（默认 `1000`）。首次切换到支持代理的二开镜像仍走既有部署流程，确认 `/health` 返回版本，管理端可连接更新代理。生成的 `<state_dir>/image.override.yml` 优先于其他 Compose 文件；手动管理时也要把它作为最后一个 `-f` 文件。

切换前代理保留当前镜像。失败结果见版本面板或 `<state_dir>/operation.json`。自动发现的通用清单不授权自动回退；人工清单仅在验证数据库兼容、并明确填写与实际旧版本一致的 `rollback_from` 时才允许自动回退。

## 跟版验收

`linkapi-dev` 已验证二开 Tag 从 CI、镜像发布、发现更新到手动安装的链路，也已验证宿主机能用 `LINKAPI_RELEASE_TOKEN` 触发跟版工作流。若官方基线已合入，工作流会成功跳过推送，此结果不证明 Actions Secret 具备实际推送分支和 Tag 的权限。等下一次官方正式 Release 后，检查自动跟版是否成功推送合并提交和 Tag、是否发出二开镜像，以及测试站是否发现该版本；不造官方版本，不切换生产。

## 首次生产切换待办

Seedance 开发和 `linkapi-dev` 验收完成后再安排。首次切换是把生产官方应用镜像换成二开镜像，不是站内「立即更新」。以下清单全部核对并获得用户明确授权后，才可操作生产。

- [ ] 确认目标里程碑 Tag、发布说明、固定镜像 digest 和测试站验收结果；核对当时生产实际运行的版本和镜像 digest，保留原部署配置和可拉取的旧镜像。
- [ ] 核对生产 Compose 文件、应用服务名、持久卷、数据库、缓存和代理路由。沿用生产 PostgreSQL 和 Redis，只替换应用容器，不重建数据库、缓存或数据卷；生产凭据仅保存在受限的生产配置中，不复用测试站配置。
- [ ] 在与生产基线一致的隔离数据库上验证官方及二开迁移、升级后的读写与回退兼容性。确认备份范围、恢复步骤和回退触发条件；如果旧应用不兼容迁移后的库，不能把换回旧镜像当作完整回退方案。
- [ ] 确认维护窗口、在途任务及扣费处理方案、更新代理启用范围和验收负责人。迁移或健康检查异常时停止推进，按预定方案处理，不自动重试迁移或回退数据。
- [ ] 经授权切换后，核对健康状态与版本、登录、既有 API、用量和扣费、Seedance 提交到结算的关键路径以及日志；如启用了生产更新代理，再核对站内版本入口，确认不会自动安装下一版。

## 发布与更新记录

版本面板仅展示当前运行版本最近一次尝试的摘要。「查询历史」打开管理侧栏的独立记录页并预筛选当前版本。记录按版本及发布、安装尝试分组，普通分支 CI 独立展示。按版本、结果和时间筛选时，服务端先筛选尝试再分页，不会截断已保存的步骤记录。站内 Actions 状态由代理启动时及每 15 分钟的后台循环同步；页面检查更新会查询 Release，但不会强制同步 Actions 历史。即时进度以 GitHub Actions 为准。

流水线按实际是否阻断发版区分失败与提醒，不按检查工具名称判断。允许失败的检查可在后续步骤用 `Advisory: <code>` 将告警标记到记录中（`code` 使用小写字母、数字和下划线，并以字母开头）；即使 GitHub 将该失败归并为成功，站点仍能显示告警。普通分支 CI 失败本身只记为提示；若该提交已打发版 Tag，正式发版任务会因 CI 未通过而失败并标红。原始 CI 日志通过记录链接在 GitHub 查看。

官方跟版在推送 Tag 前失败也会显示红色提示，并在记录的「官方自动跟版」组显示失败步骤及 Actions 链接，此时可能尚无候选版本号。后一次成功的跟版检查清除该工作流的红色提示，历史保留。红色优先于黄点，但不会撤回此前已成功发布、仍可安装的版本。

发现二开 Release 需要 **Contents** 读取权限，发现 CI 历史需要 **Actions** 读取权限。缺少 Actions 权限不阻断版本发现和安装，但无法读取相应 CI 记录或从页面触发跟版。
