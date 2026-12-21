# Seedance 视频生成 API
HappyWan 是独立视频模型，请参阅 [HappyWan 视频生成 API](happywan-user-api.md)。

使用开通 Seedance 的**本站 API Key**。已有火山方舟客户端请选择 **Ark 兼容接口**；已有 `/v1/videos` 客户端请选择 **视频接口**。两种接口使用同一个 Seedance 模型，选择其中一种提交即可，不要把同一个任务提交两次。

以下示例中，`BASE_URL` 是本站提供的 HTTPS API 根地址，不带 `/api/v3` 或 `/v1`；`API_KEY` 从本站「API 密钥」获取。示例模型为 `seedance-2.5`，以你的分组实际开放的模型名为准。提交和查询请使用同一把 Key。

| 规格 | 成片时长 | 分辨率 | 普通参考素材上限 |
| --- | --- | --- | --- |
| `seedance-2.5` | 4–30 秒 | 480p / 720p / 1080p | 30 图、10 视频、10 音频，总计 50 项 |
| `seedance-2.6` | 4–30 秒 | 720p / 1080p / 4K | 沿用 2.5 的本站请求限制 |
| `seedance-2.0-seconds` / `seedance-2.0-fast-seconds` | 4–15 秒 | 480p / 720p | 9 图、3 视频、3 音频，总计 12 项；不能只传参考音频 |

`seedance-2.6` 需由分组开通。选择 4K 时，`/v1/videos` 传 `"resolution":"4k","aspect_ratio":"16:9"`；兼容 Ark 的 `/api/v3` 请求使用 `"resolution":"4k","ratio":"16:9"`。参考价为 720p `0.68`、1080p `1.68`、4K `2.52` / 秒；成片和实测参考视频秒数同价，实际扣费以分组价卡及倍率为准。

两种入口均要求非空提示词（普通模式最多 10000 字符，首尾帧模式最多 5000 字符）。首尾帧不能与普通参考素材混用。素材使用无凭据、无片段的 HTTP(S) URL 或内联 Base64，不支持素材 ID。

## Ark 兼容接口

Ark SDK 的 Base URL 设为 `https://<本站 API 域名>/api/v3`，使用本站 Key 和模型名。现有请求可保留 Ark 的 `content` 格式；请先检查下方的兼容范围。

**1. 提交任务**

```bash
curl -fsS "$BASE_URL/api/v3/contents/generations/tasks" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: video-order-001' \
  --data '{
    "model": "seedance-2.5",
    "content": [{"type": "text", "text": "一镜到底，清晨的海浪轻轻拍打沙滩"}],
    "duration": 4,
    "resolution": "480p",
    "ratio": "16:9"
  }'
```

响应为 `{"id":"video_seedance_…"}`。保存 `id` 为 `TASK_ID`。示例的幂等键每个新任务应不同；只在重试同一个请求时复用。

**2. 查询并下载**

```bash
curl -fsS "$BASE_URL/api/v3/contents/generations/tasks/$TASK_ID" \
  -H "Authorization: Bearer $API_KEY"
```

以几秒为间隔轮询。`queued` 和 `running` 表示任务仍在处理；`failed` 或 `cancelled` 时停止轮询并检查 `error`。`succeeded` 后，从响应的 `content.video_url` 取出完整链接保存为 `VIDEO_URL`：

```bash
curl -fsS "$VIDEO_URL" -o video.mp4
```

不用发送 `Authorization`。这个链接从任务完成起最多有效 24 小时；上游提前清理文件时会更早失效。链接持有人可直接下载，请勿公开分享。

**参数与兼容范围**

| 参数 | 支持值 |
| --- | --- |
| `content` | 文本、参考图／视频／音频、首帧或首尾帧。见下方素材示例。 |
| `duration` | 见模型规格，必须为整数。省略时本站使用 5 秒，不支持 Ark 的 `-1` 自动时长。 |
| `resolution` | 见模型规格，省略时为 `720p`。 |
| `ratio` | `adaptive`（默认）、`16:9`、`9:16`、`4:3`、`3:4`、`1:1`、`21:9`。首帧或首尾帧建议使用 `adaptive`。 |
| 可选兼容值 | `generate_audio:true`、`output_format:"mp4"`、`omni_reference_task_type:"auto"`、`return_last_frame:false`、`draft:false`。 |

素材项写法如下。将需要的项放入 `content`，不必同时使用全部素材：

```json
[
  {"type":"text","text":"参考素材的镜头运动，拍一段海边日出"},
  {"type":"image_url","image_url":{"url":"https://example.com/image.jpg"},"role":"reference_image"},
  {"type":"video_url","video_url":{"url":"https://example.com/reference.mp4"},"role":"reference_video"},
  {"type":"audio_url","audio_url":{"url":"https://example.com/audio.mp3"},"role":"reference_audio"}
]
```

首帧用图片项 `role:"first_frame"`，需要首尾帧时再传一个 `role:"last_frame"` 图片项；首尾帧不能与参考图、视频、音频混传。素材 URL 必须能由生成服务访问。

目前不支持无声输出、MOV、水印设置、指定全模态子类型、样片、提取尾帧图、回调、列表和取消／删除；也不返回 Ark token 用量。4K 仅用于 `seedance-2.6`。请移除不支持的选项，而不是照搬原生 Ark 的完整请求体。

## 视频接口 `/v1/videos`

**1. 提交任务**

```bash
curl -fsS "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  --data '{
    "model": "seedance-2.5",
    "prompt": "一镜到底，清晨的海浪轻轻拍打沙滩",
    "seconds": 4,
    "resolution": "480p",
    "aspect_ratio": "16:9",
    "metadata": {"client_request_id": "video-order-001"}
  }'
```

- 仅接受 JSON。用 `seconds` 或 `duration` 指定模型支持的时长；若两者都传，值须相同。尺寸可传 `resolution` 加 `aspect_ratio`（与 Ark `ratio` 取值相同），也可单独传 `size`，例如 `854x480` 或 `adaptive-480p`。音频默认开启，只支持 `enable_audio:true`。
- 素材可传 `reference_images: [{"image_url":"…"}]`、`reference_videos: [{"video_url":"…"}]`、`reference_audios: [{"audio_url":"…"}]`；首尾帧分别用 `first_frame` 和 `last_frame` 对象，各含一个 `image_url`。素材选择规则同上。

**2. 查询并下载**

保存提交响应的 `id` 为 `TASK_ID`。轮询 `GET /v1/videos/{id}`，`queued`、`in_progress` 时继续等待，`failed` 或 `cancelled` 时停止并检查 `error`。状态为 `completed` 后，响应含最终 `usage.seconds` 和 `usage.reference_video_seconds`，通过内容接口下载，不要在查询响应中查找下载 URL。

两种协议中，查询返回 HTTP `200` 只表示查到任务，是否生成成功以响应的 `status` 为准。失败响应有 `error.code` 和 `error.message`；上游未提供可公开原因时返回通用提示。失败不计入用量、不扣费。

```bash
curl -fsS "$BASE_URL/v1/videos/$TASK_ID" \
  -H "Authorization: Bearer $API_KEY"

# 等到 status 为 completed 后执行：
curl -fsS "$BASE_URL/v1/videos/$TASK_ID/content" \
  -H "Authorization: Bearer $API_KEY" -o video.mp4
```

使用提交任务的同一把 Key 下载。两套接口均支持 `HEAD` 和 `Range` 下载请求。已结算任务也可登录本站，在「使用记录」中点击对应任务的「下载视频」。本站不存储成品，请在文件仍可下载时保存副本。

## 计费与重试

- 「使用记录」显示清晰度、成片时长和任务总耗时。总耗时包含排队和等待查询到最终结果的时间，不等于成片时长；视频任务不显示首字延迟或 Token 速率。
- 按所选分辨率的本站每秒价格，乘以**实际生成秒数 + 实际参考视频秒数**；分组有倍率时按配置计算。无参考视频时只计生成秒数。最终金额以本站「使用记录」为准。
- 将鼠标悬停在费用旁的明细图标上，可查看本单计费档位、每秒单价、计费总时长、参考视频时长和生成视频时长。缺少历史快照时，明细缺项显示为 `–`，已入账金额不变。
- 提交时会根据请求时长预占额度。有参考视频时，可在请求顶层传 `reference_video_seconds`（`0`–`30.2`，可填小数）预估参考视频总时长；这个值只影响预占，不改变最终计费。
- 提交超时或结果不明确时，不要换新标识重提。Ark 用同一个 `Idempotency-Key`（也可用 `metadata.client_request_id`，若两者都填则必须相同），视频接口用同一个 `metadata.client_request_id`，并保持请求参数不变。Ark 长时间停在 `running`，或视频接口持续返回 `submission_unknown`、`needs_review`、`query_blocked` 时，请带任务 ID 或请求标识联系站点支持。
- `400`：检查参数和兼容范围；`401`／`403`：检查 Key 和分组权限；`402`：检查额度；`404`：检查任务 ID 和创建任务的 Key，下载时另检查签名是否过期或成品是否已清理；`409`：检查是否在任务完成前下载，或对同一幂等标识修改了请求参数。
