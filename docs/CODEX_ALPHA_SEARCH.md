# Codex 独立网页搜索

`POST /v1/alpha/search`、`POST /alpha/search` 和 `POST /backend-api/codex/alpha/search` 共用此功能。默认不接管，也不修改模型账号调度。

1. 在「系统设置 → Web Search 模拟」启用并配置 Brave、Tavily 或 Exa。建议设置 provider 配额。查询文本和回看天数、域名等搜索参数会发送给实际使用的 provider；不会发送对话历史、模型凭据或用户 API Key。
2. 在「渠道 → 编辑 → OpenAI → Codex 独立网页搜索」勾选要接管的已关联分组。这些分组的三个搜索入口均在模型选号前接管，支持的普通 `commands.search_query` 直接走 provider。禁用全局模拟、provider 故障或额度耗尽时，这些请求不会回落到模型账号。要恢复旧链路，请取消相应分组的勾选。
3. 在 OpenAI 分组的「Codex 网页搜索计费」设置 `web_search_price_per_call`。未配置时单价为 $0.01/次，`0` 免费。每个成功 HTTP 请求计一次，包括有效的空结果；多查询和 provider 切换不向用户重复收费。provider 自身按其实际调用计入 provider 配额。成功用量的上游端点为 `/internal/web-search/<provider>`，由自动创建的不可调度账号 `Codex Web Search (billing only)` 归属，不应改动该账号。

接管支持最多五条普通查询，支持域名和回看日期筛选。网页打开、文献检索等不支持的命令无论单独调用还是与普通查询混合，均由本站返回 `400`，不选号也不计费。客户端设置 `external_web_access: false` 时也返回 `400`。
