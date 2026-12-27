export default {
  modelSync: {
    accountTitle: 'Follow the upstream model list',
    accountHint: 'Fetch models with this account’s API key every 10 minutes. Models missing from two valid lists stop receiving requests. Failed fetches preserve the last result. Manual mappings and allowlists still apply.',
    channelTitle: 'Upstream channel pricing',
    channelHint: 'Choose an OpenAI API key account assigned to this channel with model sync enabled. Imports fill gaps at upstream public base prices without overwriting existing prices. Tiered, per-request, and media pricing is not imported.',
    accountId: 'Source account ID (blank to disable)',
    autoImport: 'Fill missing prices and send an email',
    email: 'Notification email address',
    check: 'Check gaps using the saved settings',
    checkFailed: 'Could not check this channel for missing prices',
    status: {
      disabled: 'No pricing source configured',
      waiting_for_catalog: 'Waiting for the first valid model list',
      source_ineligible: 'The source account is unavailable or model sync is off',
      source_not_bound: 'The source account is not assigned to an OpenAI group in this channel',
      checked: 'Prices checked (an empty list means there are no missing prices)',
      response_billing: 'Response model billing shows potential gaps without importing prices',
    },
  },
}
