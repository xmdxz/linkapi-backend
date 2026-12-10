# HappyWan 视频生成 API

HappyWan 使用独立分组的**本站 API Key**，支持 `happywan-seconds`（按秒）和 `happywan`（按条＋参考视频按秒）。使用 `/v1/videos` 提交、查询和下载；不使用 Seedance 的 Ark 兼容入口，也不允许两款模型互相映射。具体可用模型以分组开通状态为准。`BASE_URL` 为本站提供的 API 根地址（不含 `/v1`）。

## 提交、查询与下载

```bash
curl -fsS "$BASE_URL/v1/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "happywan-seconds",
    "prompt": "海浪轻拍礁石，镜头缓慢推近",
    "seconds": 5,
    "resolution": "720p",
    "aspect_ratio": "16:9",
    "metadata": {"client_request_id": "example-unique-id"}
  }'
```

保存响应中的 `id`（`TASK_ID`）。同一请求重试应保留同一个 `client_request_id` 和相同请求体；新任务用新标识。任务提交后不要并行换标识重试。`submission_unknown`、`needs_review` 或 `query_blocked` 表示结果待核实，继续查询原任务或联系管理员。

```bash
curl -fsS -H "Authorization: Bearer $API_KEY" "$BASE_URL/v1/videos/$TASK_ID"
# 仅在 status 为 completed 后下载；使用提交时的同一把 Key。
curl -fsS -H "Authorization: Bearer $API_KEY" "$BASE_URL/v1/videos/$TASK_ID/content" -o video.mp4
```

## 参数与计费

- `seconds` 为 4–45 的整数。可使用支持的 `size`（如 `1280x720`），或者同时指定 `resolution`、`aspect_ratio`。分辨率为 `480p`、`720p` 或 `1080p`，支持 `adaptive` 画幅。模型交付带原音轨的视频，不支持 `enable_audio: false`。
- 参考素材支持 HTTP(S) 链接和限定格式的 Base64 data URL。最多 50 张参考图、10 段参考视频、10 段参考音频，总计最多 70 项。不能只传参考音频；首尾帧不能与普通参考素材混用。单段参考视频或音频时长为 1.8–45.2 秒，每种参考媒体的总时长分别不得超过 45.2 秒，由上游检查。
- `happywan-seconds`：**（生成秒数 + 上游实测参考视频秒数） × 分辨率档位秒价**。
- `happywan`：**分辨率档位基础条价 + 上游实测参考视频秒数 × 参考秒价**。同一分辨率、无参考视频时，4 秒和 45 秒的基础费用相同。
- 两种方式均以分组的实际价卡和费率为准。可传 `reference_video_seconds`（0–45.2，可含小数）作为预占估计；仅在包含参考视频时可填非零值。它不是最终用量或扣费上限。缺少可信最终用量时任务继续等待计量，不以估计值结算。
