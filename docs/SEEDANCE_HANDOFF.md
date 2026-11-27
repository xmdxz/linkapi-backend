# Seedance 2.5 后端开发交接

## 开发位置和目标

- 后端开发仓库在 `/home/ubuntu/project/sub2api-custom`，分支为 `custom`。首版基于官方 `v0.1.176`，提交 `e803e3851c0a7e222cfadeafad7b8636ab959d11`。`upstream` 指向 `https://github.com/Wei-Shaw/sub2api.git`。官方源码参考仍在 `/home/ubuntu/project/sub2api`，前端二开仍在 `/home/ubuntu/project/sub2api-frontend/frontend-dev`。前端仓已有其他未提交改动。
- 首版目标是用本站 API Key、分组、余额和用量明细销售上游 Seedance 2.5。后端做鉴权、协议转发、任务归属和按用量结算。提示词、参考素材和视频内容透传，后端无需转码或保存素材与成品。
- 首版以 `v0.1.176` 为基线，保留现有 PostgreSQL 表结构，无新增 SQL 迁移。用现有 Redis 保存任务状态，现有账务接口负责扣费和记录用量。后续官方版本自带的数据库迁移按跟版流程处理。
- 本次交接只完成了评估、一次真实上游验收和开发仓初始化。后端实现、隔离验收、发布自动化和生产切换均待完成。生产发布需要用户授权。

## 上游事实和实测证据

上游对本站交付的是 NewAPI 视频协议。生成域名为 `https://nocf.llmgw.xyz`，模型名固定为 `seedance-2.5`。供应商示例在当前主机的 `/home/ubuntu/project/sub2api-frontend/video/seedance/SD2.5.js`，声明为 NewAPI Task Plugin API v1、插件版本 `1.0.24`。该文件仅留在本机，被前端仓的 Git 忽略规则排除。换工作区时使用这个绝对路径。

| 验证项 | 实测结果 |
| --- | --- |
| 模型和提交 | `/v1/models` 已认证查询返回 `200` 并列出 `seedance-2.5`。只提交了一次 JSON `/v1/videos`，480p、`854x480`、4 秒、纯文生，保留音轨。提交返回 `200`。 |
| 任务 | `task_zZwKWNYcm4F2xyfgNwiDlSXVxKpASDUK`。2026-11-27 03:12:47 UTC 提交，查询依次见到 `queued`、`in_progress`、`completed`，面板状态为 `SUCCESS`。面板时间戳显示从提交到完成 199 秒。 |
| 最终用量 | `usage.state=final`，`seconds=4`，`reference_video_seconds=0`，结果尺寸 `854x480`。 |
| 下载 | 上游内容接口接受 `Range: bytes=0-1023`，返回 `206` 和 1,024 字节视频数据。 |
| 实扣 | 面板任务记录与关联消费记录均为 `600000` 额度，分组倍率 `1`。公开配置是 USD 口径，每 `$1` 对应 `500000` 额度，本单实扣 `$1.20`，与 `4 × 0.30` 一致。 |

面板域名是上游公开 `/api/status` 公布的 `https://api.llmgw.xyz`。面板访问令牌可读 `GET /api/task/self?task_id=<id>` 和 `GET /api/log/self`。消费记录用模型、任务时间和日志中关联的任务 ID 核对。生成域名上的这两条面板路由以及测试时的 `/api/usage/token` 返回 `404`。生成和面板对账使用不同凭据，从服务器配置注入。业务运行时按视频查询返回的用量结算，面板用于核对实际成本。

已验证的是这一笔 480p 纯文生任务。带参考视频的最终计量、720p 和 1080p 实扣、失败或取消时的上游扣款规则仍待真实验证。曾用本地模拟验证过 `completed` 但计量未完成、带小数的最终用量和 `Range` 请求构建。

## 请求、状态和结算契约

- 提交用 `POST /v1/videos` 和 JSON，查询用 `GET /v1/videos/{id}`，提交响应接受 `id` 或 `task_id`。`seconds` 或 `duration` 必须是 4–30 秒整数，两者同时传入须一致。尺寸用合法 `size`，或同时提供 `resolution` 和 `aspect_ratio`。示例包含三档分辨率和各自允许的比例，配置和校验以示例为准。
- 新提交要求 `enable_audio=true`，缺省为 `true`。示例支持参考图片、视频、音频和首尾帧及相应互斥校验。JSON 体上限为 64 MiB，`multipart` 和 `remix` 不在交付协议内。可传 `metadata.client_request_id`，上游对重试的幂等保证尚未实测。本站要以自身任务记录和请求标识防重。
- `queued`、`pending` 为排队，`processing`、`in_progress` 为生成中。`query_blocked`、`submission_unknown`、`needs_review` 继续查原任务。`failed`、`cancelled` 是失败类终态。`completed` 但最终用量仍缺失，示例保持进行中，进度 `99%`。临时查询失败保留任务状态和原绑定。
- 新协议完成计量要求 `usage.version=1`、`state=final`，并校验两个秒数字段。参考视频实测秒数可带小数，上界为 `30.2`。已知无参考视频时应为 `0`。带参考视频时示例按件数检查最低总秒数，每段至少 `1.8` 秒。示例的旧协议回退仅用于完全没有 `usage` 且明确无参考视频的任务，此时用响应 `seconds`。提交阶段的参考秒数 `0` 是占位。
- 内容用 `GET` 或 `HEAD /v1/videos/{id}/content?proxy=1`。示例发送 `X-Media-Protocol: openai_video`、禁止缓存，按需发送 `X-Media-Request-Method: HEAD`，转发 `Range`、`If-Range`、`If-None-Match` 和 `If-Modified-Since`。本站通过本站任务 ID 提供下载，代理上游响应流，避免泄露上游密钥及私有素材地址。

| 分辨率 | 上游每秒成本 |
| --- | ---: |
| 480p | `$0.30` |
| 720p | `$0.55` |
| 1080p | `$1.10` |

成本公式为 `(生成秒数 + 参考视频实测秒数) × 档位成本单价`。本站按独立配置的售价和分组规则扣费。冻结提交时的分辨率、售价和结算归属，使用可信最终用量和十进制金额计算。例如 720p 生成 5 秒加参考视频 2.5 秒，上游公式结果为 `$4.125`。480p 生成 4 秒加约 2 秒参考视频的后续实测预计 `$1.80`，以真实用量和日志为准。

## 宿主实现和验收

1. 从现有 `/v1/videos` 按模型进入专用 Seedance 适配。使用独立上游账号和分组，沿用站点鉴权、额度和并发控制。生产 `ai.xhhyxx.online`、`api.xhhyxx.online` 已经把 `/v1/videos` 交给 Sub2API 的 `127.0.0.1:8080`。保持原有 Grok 视频和其他 API 行为，隔离验收时确认大 JSON 体限制与下载流支持。
2. Redis 保存本站任务 ID、上游任务 ID、用户、Key、分组、上游账号、价格快照、用量和结算状态。已核对生产 Redis 的 AOF 为 `everysec`，`/data` 已绑定容器外目录。参考现有 Redis 异步任务存储，设计可恢复的后台轮询与待对账状态。应用重启、同一任务并发轮询和提交结果不明都要可恢复，提交结果不明时继续核对原请求，避免重复创建付费任务。
3. 查询和下载用提交时的绑定校验归属。最终结算复用 Sub2API 已有账务事务和去重，使用稳定的本站任务 ID，余额或订阅、Key 配额和用量明细写现有表。并发提交场景要验证额度控制，完成后只扣一次。计量长时间不可用时保留待对账状态。
4. 隔离验收先使用模拟上游，覆盖 4 秒无参考、超过 Grok 原有 15 秒限制、带小数的参考视频、最终用量延迟、失败与重试、跨 Key 访问、重复入账、进程重启恢复和 `206` 下载。真实上游验收以现有 `$1.20` 成功样本为基准，后续付费样本单独授权。

参考现有实现。 [Redis 任务存储](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/repository/image_task_store.go) · [账务事务和去重](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/repository/usage_billing_repo.go) · [生产基线路由](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/server/routes/gateway.go)

## 方案取舍

- 官方 `v0.2.25` 的 Seedance 支持火山方舟 Ark `/api/v3/contents/generations/tasks`，用 `succeeded` 和 `usage.completion_tokens` 结算。上游内部可用火山，同时向我们开放 NewAPI。生成域名的 Ark 路径未认证探测返回 `404`，以供应商实际交付的 JS 为接入契约。[官方 Ark 文档](https://github.com/Wei-Shaw/sub2api/blob/v0.2.25/docs/seedance-api.md)
- `v0.1.176` 没有插件宿主，已核对的 `v0.2.25` 插件能力限 OpenAI OAuth 出站传输。`SD2.5.js` 是 NewAPI 的任务插件契约。首版在 Sub2API 中实现专用适配即可。[官方插件契约](https://github.com/Wei-Shaw/sub2api/blob/v0.2.25/backend/pkg/pluginapi/README.md)
- Grok 加独立协议适配能做受限试点，但 Grok 计量只接受 1–15 秒整数，而且客户端查询或下载才触发扣费。已选定直接二开后端，支持 4–30 秒、小数参考时长和后台收尾。[Grok 时长限制](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/service/video_billing_resolution.go) · [Grok 结算触发点](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/handler/grok_media.go)

## 跟版和生产切换

- `upstream` 用来获取官方提交和标签，私有后端仓配置为 `origin`，用来保存二开分支和发布分支。执行 `git fetch upstream --tags` 会更新官方引用，当前 `custom` 分支保持原位。官方发布新版后，以新版标签创建发布分支，移植 Seedance 的小批提交，验收后用官方 Dockerfile 构建带二开版本标签的镜像。把完成的分支推到自己的 `origin`。
- 现有页面的「立即更新」下载官方二进制并替换程序。后续一键更新可以保留按钮，改为从自有发布清单读取已验收镜像，并由宿主机更新服务切换 Compose 的 `sub2api` 服务。CI 构建和回归测试应在点击前完成。此工作独立于首版 Seedance 接入。[现有更新实现](https://github.com/Wei-Shaw/sub2api/blob/v0.1.176/backend/internal/service/update_service.go#L163)
- 2026-11-27 核对生产容器 `weishaw/sub2api:latest`，实际运行官方 `v0.2.25`（`348997267`）。官方更新流程没有自动备份 PostgreSQL，程序文件 `.backup` 是二进制备份。评估时核对到本站内置定时备份开关已开、S3 未配置、成功记录为 0。未确认外部备份。后续如果同时升级官方基线，需把官方启动迁移与本次 Seedance 的零新增迁移分开验收。[官方 Docker 及迁移文档](https://github.com/Wei-Shaw/sub2api/blob/v0.2.25/deploy/README.md)

现在已经配置官方 `upstream`。创建自己的空后端仓库后，在开发目录执行以下命令，把占位符替换成实际仓库 URL。

```bash
git remote add origin 'YOUR_PRIVATE_BACKEND_REPOSITORY_URL'
git push -u origin custom
```

这会保存交接文档和 `custom` 分支所基于的官方提交。日常二开在本地提交后用 `git push` 更新自己的仓库。需要查看官方新版本时执行 `git fetch upstream --tags`。设置上述分支跟踪后，`custom` 上的默认 `git pull` 从自己的 `origin` 同步。

发布分支 `release/v0.2.25` 以官方 `v0.2.25` 标签为基线。官方 Ark 任务路由和本站 NewAPI 视频任务分别处理。

## 后端运行配置

为 Seedance 使用独立的 OpenAI API Key 类型上游账号和专用分组，账号需要绑定该组。账号的 `base_url` 和 `api_key` 从管理员服务端设置读取。运行配置可使用以下环境变量启用提交。

| 环境变量 | 值 |
| --- | --- |
| `SEEDANCE_GROUP_ID` | 专用站内分组 ID |
| `SEEDANCE_ACCOUNT_ID` | 专用上游账号 ID |
| `SEEDANCE_PRICE_480P` | 480p 本站每秒售价，USD 十进制 |
| `SEEDANCE_PRICE_720P` | 720p 本站每秒售价，USD 十进制 |
| `SEEDANCE_PRICE_1080P` | 1080p 本站每秒售价，USD 十进制 |

提交时冻结售价和分组视频倍率，等待最终计量期间预占 30 秒生成的售价。有参考视频时额外预占 30.2 秒的售价。预占参与 Seedance 并发提交的额度校验。完成后按实际计量扣款，释放预占。任务状态、预占和请求去重键随 Redis 持久化，扣费、Key 配额和用量行通过同一 PostgreSQL 事务入账。反向代理和网关请求体上限应至少为 64 MiB，内容路由应支持流式下载。

提交重试应保留 `metadata.client_request_id` 和相同输入。本站把稳定任务 ID 作为发送给上游的 `metadata.client_request_id`。上游响应不明且未取得任务 ID 时，本站保留该任务为 `submission_unknown`。管理员核对上游的原请求后，可调用 `POST /api/v1/admin/seedance/videos/{id}/reconcile` 提交 `{"upstream_id":"task_..."}` 恢复轮询。若确认上游未创建任务，则提交 `{"rejected":true}` 结束任务并释放预占。

隔离验收从 `backend/` 执行。测试会对指定的临时数据库执行基线迁移，通过本地模拟上游测试视频接口。

```bash
SUB2API_SEEDANCE_TEST_POSTGRES='<隔离 PostgreSQL DSN>' \
SUB2API_SEEDANCE_TEST_REDIS='<隔离 Redis host:port>' \
go test -tags integration ./internal/server/routes -run '^TestSeedanceVideoIsolation$' -count=1
```
