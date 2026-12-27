export default {
  modelSync: {
    accountTitle: '跟随上游模型列表',
    accountHint: '每 10 分钟使用本账号密钥读取上游模型。连续两次有效列表都缺少的模型停止调度；请求失败保留上次结果。手工设置的模型映射和白名单仍然有效。',
    channelTitle: '上游渠道定价',
    channelHint: '指定本渠道分组绑定且已开启模型同步的 OpenAI API Key 账号。只按上游公开基础价补齐缺价，不覆盖已有售价。暂不自动写入阶梯、按次和多媒体价格。',
    accountId: '来源账号 ID（留空关闭）',
    autoImport: '自动补齐缺失售价并发邮件',
    email: '接收通知的邮箱',
    check: '查看已保存配置的缺价',
    checkFailed: '读取渠道缺价失败',
    status: {
      disabled: '尚未配置定价来源',
      waiting_for_catalog: '等待首次有效的上游模型列表',
      source_ineligible: '来源账号不可用或未开启模型同步',
      source_not_bound: '来源账号未绑定本渠道的 OpenAI 分组',
      checked: '已检查缺价（下方为空表示当前没有缺价）',
      response_billing: '按响应模型计费时只显示候选缺价，不自动写入',
    },
  },
}
