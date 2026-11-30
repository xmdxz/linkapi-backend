# Seedance 接入维护说明

本文供站点维护者使用。提交、查询和下载示例见[用户 API 对接文档](seedance-user-api.md)。

## NewAPI 上游兼容

在账号端点能力选 **Seedance (NewAPI)**，绑定允许媒体生成的分组，为该组关联渠道并配置模型的「视频（按秒）」售价，再签发本站 Key，即可使用 Ark 或 `/v1/videos` 提交。Ark 根据现有调度结果选择原生转发或 NewAPI 转换；`/v1/videos` 只会选 NewAPI Seedance 账号来处理 Seedance 请求。模型名沿用账号映射，没映射时直接发送请求模型名，例如 `seedance-2.5`。全程不需要额外的环境配置。见 [后台配置流程](SEEDANCE_HANDOFF.md#后端运行配置)。

- 下载按需向上游发起请求并流式转发，不预下载或保存视频。Ark 兼容响应的签名下载链接优先使用后台「API 端点地址」（须为 HTTPS），未设置时使用查询请求的 Host。反代须保留公网 Host 或明确配置 API 端点地址，并且不记录 `/v1/seedance/download/` 的查询串。
- 任务归属用户和完整管理员可从各自的「使用记录」获取短时下载链接；管理端仅向有权限的管理员签发，受限管理密钥不开放。用量显示实际分辨率、成片秒数和提交到取得最终结果的总耗时，不使用首字或 TPS 指标。

### 上游待对齐清单

对照供应商 `SD2.5.js`（v1.0.24）和[火山方舟中国站 Seedance 2.5 创建任务文档](https://docs.volcengine.com/docs/ark/create-video-generation-task-api?lang=zh)。下表是当前供应商公开协议未暴露的能力，不代表其内部模型不支持。

| 类别 | 请供应商开放或确认 |
| --- | --- |
| 自动时长 | 支持 `duration:-1`（Ark 默认），并在提交或查询中返回可用于预占的时长信息、在完成时返回最终计费秒数。现只接受 4–30 秒整数。 |
| 全模态任务类型 | 支持 `omni_reference_task_type: reference / edit / extend` 及对应校验。现有 `mode:"reference"` 只校验输入组合，不会透传官方子类型；请另确认隐式视频编辑、延长的支持范围及约束。 |
| 音频 | 支持 `generate_audio:false`（无声输出），以及只传参考音频、不附提示词或视觉素材。 |
| 成品 | 支持旗舰版 `resolution:"4k"`、`output_format:"mov"`、`watermark:true/false`（并确认默认是否无水印）、`return_last_frame:true` 及尾帧图的下载地址。 |
| 图片输入 | 内联 Base64 目前只接受 PNG、JPEG、GIF；请补齐或确认 Ark 文档列出的 WebP、BMP、TIFF、HEIC、HEIF，另确认公网 URL 输入是否已有这些格式的支持。 |
| 样片 | 支持 `draft:true`，以及提交 `content[].type:"draft_task"` 和样片 ID 生成正式视频。 |
| 任务控制 | 支持 `callback_url`、`execution_expires_after`、`priority`、`safety_identifier`，以及方舟的列表、取消／删除接口和对应状态语义。 |
| 素材和查询结果 | 确认是否支持方舟素材库 `asset://<ASSET_ID>` 及其归属、授权和标识格式；现有上游 `asset_id` 不能视为所有方舟素材 ID 通用。若能开放，提供方舟 token 用量和官方签名直链，并说明链接期限；当前公开接口提供按秒用量和受鉴权的成品下载端点，本站已提供自己的可直下链接。 |

`tools.web_search` 出现在方舟通用创建文档中，但该条没有明确 Seedance 2.5 的适用性，未列为已确认的 2.5 差项。

## 原生 Ark 配置

1. 创建 OpenAI 平台的 **API Key** 账号，填写 Ark API Key，Base URL 使用 `https://ark.cn-beijing.volces.com/api/v3`。兼容服务可填写自己的 `/api/v3` 或 `/v3` Base URL。
2. 在账号的端点能力中勾选 **Seedance (Ark)**。默认不启用，避免请求误调度到其他 OpenAI 账号。支持创建、编辑与批量编辑。
3. 将账号加入 OpenAI 分组并启用分组的「允许图片生成」媒体权限；合成分组也可路由到这些账号。
4. 配置模型映射，例如将公开模型名 `seedance-video` 映射到实际 `doubao-seedance-*` 模型或 `ep-*` 推理接入点。配置对应模型的输出 token 价格；本接口不使用 Grok 的按秒视频价格。

## 原生 Ark 调用

```bash
curl "$SUB2API_BASE_URL/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $SUB2API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "seedance-video",
    "content": [{"type": "text", "text": "海浪轻轻拍打沙滩"}],
    "duration": 5,
    "resolution": "720p",
    "ratio": "16:9",
    "generate_audio": true
  }'

# 使用创建响应中的原生 id 查询，直至 succeeded / failed / cancelled 等终态。
curl "$SUB2API_BASE_URL/api/v3/contents/generations/tasks/$TASK_ID" \
  -H "Authorization: Bearer $SUB2API_KEY"

curl -X DELETE "$SUB2API_BASE_URL/api/v3/contents/generations/tasks/$TASK_ID" \
  -H "Authorization: Bearer $SUB2API_KEY"
```

亦支持 `/v3`、`/v1` 和无版本前缀别名。Ark SDK 的 Base URL 可改为 `$SUB2API_BASE_URL/api/v3`。文本、图片、视频、音频内容、角色及扩展参数原样传递，仅按账号配置改写模型名；响应保持上游原生格式。

## 原生 Ark 任务与计费

- 查询和删除只能访问同一用户、同一 API Key、同一分组创建的任务，并始终使用原提交账号；不会转到其他账号查询。
- 创建时不扣 token 用量。首次查询到 `succeeded` 后，根据上游 `usage.completion_tokens` 计费；重复查询由共享缓存声明和持久化用量去重共同保护。失败、排队及运行中的任务不计费。
- Redis 保存任务绑定及创建时的模型快照，默认 24 小时。需保留 Redis 状态并在有效期内查询完成结果。当前不会后台轮询；只使用回调而不查询的任务不会自动结算。
- 不开放上游的任务列表接口，防止共享账号的任务泄露给其他用户。删除遵循上游语义，不自动退款。
- 异步创建的上游错误不自动重试，以免重复创建付费任务。

协议依据：[火山官方 Go SDK](https://github.com/volcengine/volcengine-go-sdk/blob/master/service/arkruntime/model/content_generation.go)、[创建任务文档](https://www.volcengine.com/docs/82379/1520757)、[查询任务文档](https://www.volcengine.com/docs/82379/1521309)。
