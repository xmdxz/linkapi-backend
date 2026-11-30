# Seedance 2.5 后端开发交接

## 当前实现

- NewAPI 适配使用本站 API Key、分组和上游账号处理请求，按任务归属查询及下载，按最终用量扣费。成品仅在用户请求下载时从上游流式转发，不预下载、不转码、不落盘。
- Seedance 任务状态存 Redis，账务沿用现有 PostgreSQL 表，Seedance 本身不新增 SQL 迁移。官方 Ark 和本站 NewAPI 是独立接入，不能混用上游地址、请求格式或计费字段。
- NewAPI 两种入口均在提交时记录客户端 IP，异步结算时写入既有用量日志字段；旧记录没有采集到的 IP 不回填。用户用量下载限任务归属用户；完整管理员可从管理端用量记录下载，受限管理密钥不具备此权限。两者复用同一个短时签名下载机制。
- 用量列表复用已有视频数量、分辨率、成片秒数和 `duration_ms`。总耗时从提交计至本站取得最终结果，包含排队和轮询等待；成片时长不等于总耗时，视频不计首字或 Token 速率。
- 费用浮层按需读取原任务的结算快照，显示计费档位、每秒售价、计费总秒数、参考视频秒数和生成秒数。缺少快照时保留已入账金额，不用现价反推历史秒价。
- 同一个 NewAPI Seedance 分组支持两套调用协议，见[用户 API 文档](seedance-user-api.md)。两者复用账号模型映射和按秒计费，原生 Ark 上游的配置另见[维护说明](seedance-api.md)。

## 当前验收记录

- `linkapi-dev` 本地测试镜像 `0.2.26-custom.112910` 已通过本机及公网健康检查；用户和管理端的用量下载入口未登录均返回 `401`。这不是正式发布镜像，也不代表独立生产前端已发布。
- 用量改动已通过后端相关单测与 API 契约检查、内嵌前端 73 项测试及类型检查。最后一轮隔离数据库端到端用例因未配置隔离 PostgreSQL 和 Redis 而跳过，不计为已通过。
- 下一步以[首次生产切换清单](COMPOSE_UPDATES.md#首次生产切换待办)为准，验收正式镜像和独立前端产物。常规验证使用模拟上游，新增付费生成与生产切换须分别取得授权。

## 上游事实和实测证据

上游对本站交付的是 NewAPI 视频协议。生成域名为 `https://nocf.llmgw.xyz`，模型名固定为 `seedance-2.5`。供应商示例在当前主机的 `/home/ubuntu/project/sub2api-frontend/video/seedance/SD2.5.js`，声明为 NewAPI Task Plugin API v1、插件版本 `1.0.24`。该文件仅留在本机，被前端仓的 Git 忽略规则排除。换工作区时使用这个绝对路径。

- 已用真实上游验证 480p、4 秒、无参考视频场景：提交、查询、生成完成、下载及用量扣费。完成用量为 4 秒生成、0 秒参考视频；上游内容端点支持 `Range` 并返回 `206`。带参考视频、720p／1080p 以及上游异常扣费规则仍需真实对账；模拟覆盖不等于实扣验收。
- 日常对账通过上游面板 `GET /api/task/self?task_id=<id>` 与 `GET /api/log/self`，按任务 ID、模型和时间核对关联消费记录。生成和面板使用各自的凭据；运行时以视频查询返回的可信最终用量结算，不依赖面板接口。

## 请求、状态和结算契约

- 提交用 `POST /v1/videos` 和 JSON，查询用 `GET /v1/videos/{id}`，提交响应接受 `id` 或 `task_id`。`seconds` 或 `duration` 必须是 4–30 秒整数，两者同时传入须一致。尺寸用合法 `size`，或同时提供 `resolution` 和 `aspect_ratio`。示例包含三档分辨率和各自允许的比例，配置和校验以示例为准。
- 新提交要求 `enable_audio=true`，缺省为 `true`。示例支持参考图片、视频、音频和首尾帧及相应互斥校验。JSON 体上限为 64 MiB，`multipart` 和 `remix` 不在交付协议内。可传 `metadata.client_request_id`，上游对重试的幂等保证尚未实测。本站要以自身任务记录和请求标识防重。
- `queued`、`pending` 为排队，`processing`、`in_progress` 为生成中。`query_blocked`、`submission_unknown`、`needs_review` 继续查原任务。`failed`、`cancelled` 是失败类终态。`completed` 但最终用量仍缺失，示例保持进行中，进度 `99%`。临时查询失败保留任务状态和原绑定。
- 新协议完成计量要求 `usage.version=1`、`state=final`，并校验两个秒数字段。参考视频实测秒数可带小数，上界为 `30.2`。已知无参考视频时应为 `0`。带参考视频时示例按件数检查最低总秒数，每段至少 `1.8` 秒。示例的旧协议回退仅用于完全没有 `usage` 且明确无参考视频的任务，此时用响应 `seconds`。提交阶段的参考秒数 `0` 是占位。
- 内容用 `GET` 或 `HEAD /v1/videos/{id}/content?proxy=1`。示例发送 `X-Media-Protocol: openai_video`、禁止缓存，按需发送 `X-Media-Request-Method: HEAD`，转发 `Range`、`If-Range`、`If-None-Match` 和 `If-Modified-Since`。本站通过本站任务 ID 提供下载，代理上游响应流，避免泄露上游密钥及私有素材地址。

| 分辨率 | 上游每秒成本 |
| --- | ---: |
| 480p | `0.25` |
| 720p | `0.50` |
| 1080p | `1.05` |

成本公式为 `(生成秒数 + 参考视频实测秒数) × 档位成本单价`。在「渠道管理 → 自定义账号统计规则」为上游账号或分组配置视频（按秒）价卡，模型匹配发给上游的模型名，按首条命中规则取价；不依赖「应用模型定价到账号统计」开关。未命中时沿用该开关和兼容旧成本兜底。提交时冻结成本、售价和结算归属，按上游可信最终用量计算；历史用量不会重算。

## 宿主实现和验收

1. `/v1/videos` 按模型进入专用 Seedance 适配。使用独立上游账号和分组，沿用站点鉴权、额度和并发控制。保持原有 Grok 视频和其他 API 行为，验收时确认大 JSON 体限制与下载流支持。
2. Redis 保存本站任务 ID、上游任务 ID、用户、Key、分组、上游账号、价格快照、用量和结算状态。验收覆盖应用重启后的后台轮询、同一任务并发查询及提交结果不明时的对账。提交不明时核对原请求，避免重复创建付费任务。
3. 查询和 NewAPI 下载用提交时的绑定校验归属；Ark 的下载链接由已验证归属的查询响应签发，只授权单个已完成成品。反向代理不要记录 `/v1/seedance/download/` 的查询串。最终结算复用 Sub2API 已有账务事务和去重，使用稳定的本站任务 ID，余额或订阅、Key 配额和用量明细写现有表。并发提交场景要验证额度控制，完成后只扣一次。计量长时间不可用时保留待对账状态。
4. 隔离验收先使用模拟上游，覆盖 4 秒无参考、超过 15 秒的生成、带小数的参考视频、最终用量延迟、失败与重试、跨 Key 访问、重复入账、进程重启恢复和 `206` 下载。新增真实付费样本单独授权；对账以当时生效的价卡及最终用量为准。

代码入口：[路由](../backend/internal/server/routes/gateway.go)、[请求处理](../backend/internal/handler/seedance_video.go)、[任务和计费](../backend/internal/service/seedance.go)、[后台轮询](../backend/internal/service/seedance_worker.go)、[Redis 任务存储](../backend/internal/repository/seedance_task_store.go)。

## 后端运行配置

通过后台配置即可启用 NewAPI Seedance；不需要填写账号／分组 ID 到环境变量，也不需要重启。

1. 在「分组管理」新建或编辑 OpenAI 分组，开启「允许图片生成」媒体权限。测试可用普通计费分组、倍率 `1`；如启用模型白名单，放行客户端请求的模型名。
2. 在「账号管理」新建 **OpenAI → API Key** 上游账号，Base URL 填 `https://nocf.llmgw.xyz`，在页面密钥字段填写供应商 Key。在端点能力中选择 **Seedance (NewAPI)** 并绑定该分组；专用视频账号只需勾选这项。原生火山账号选 **Seedance (Ark)**。使用上游原名时不必添加模型映射。
3. 在「渠道管理」绑定该分组，按渠道的计费模型来源添加 OpenAI 模型价卡（例如 `seedance-2.5`），计费模式选「视频（按秒）」，填 `480p`、`720p`、`1080p` 的本站售价（USD/秒）。输出和参考视频使用同一档每秒价，不需要单独配置参考视频价。
4. 在「API 密钥」为同一分组创建本站 Key，测试用户需有可用余额或订阅额度。保存后即可调用，不需要再提供 ID。
5. 对外提供该环境的 API 域名、已启用 Seedance 的分组和实际模型名。用[用户 API 文档](seedance-user-api.md)分别验证 `/api/v3` 和 `/v1/videos` 的调用。

提交按请求生成秒数预占。上游提交协议没有参考视频时长参数，默认不额外预占；调用方可在请求顶层提供 `reference_video_seconds`（0–30.2，可小数）作为参考视频总时长估计，仅用于本站预占，不透传上游。预占参与并发额度校验，不是结算上限。完成后按上游可信最终用量实扣并释放预占；实际费用超出可用余额时，沿用现有用量扣费的透支行为。任务状态、预占和请求去重键随 Redis 持久化，扣费、Key 配额和用量行通过同一 PostgreSQL 事务入账。反向代理和网关请求体上限应至少为 64 MiB，内容路由应支持流式下载。

提交重试应保留 `metadata.client_request_id` 和相同输入。本站把稳定任务 ID 作为发送给上游的 `metadata.client_request_id`。上游响应不明且未取得任务 ID 时，本站保留该任务为 `submission_unknown`。管理员核对上游的原请求后，可调用 `POST /api/v1/admin/seedance/videos/{id}/reconcile` 提交 `{"upstream_id":"task_..."}` 恢复轮询。若确认上游未创建任务，则提交 `{"rejected":true}` 结束任务并释放预占。

隔离验收从 `backend/` 执行。测试会对指定的隔离数据库执行基线迁移，通过本地模拟上游测试视频接口。可通过 `SUB2API_SEEDANCE_TEST_REDIS_DB` 指定专用、未被其他服务使用的 Redis 库编号。

```bash
SUB2API_SEEDANCE_TEST_POSTGRES='<隔离 PostgreSQL DSN>' \
SUB2API_SEEDANCE_TEST_REDIS='<隔离 Redis host:port>' \
go test -tags integration ./internal/server/routes -run '^TestSeedanceVideoIsolation$' -count=1
```
