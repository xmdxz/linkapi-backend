-- Only provision the existing NewAPI Seedance channel/account/cost bindings.
-- Preserve operator-configured 2.6 pricing and mappings; do not broaden group allowlists.
WITH target_channels AS (
    SELECT channel.id
    FROM channels AS channel
    WHERE channel.name = 'Seedance' AND channel.billing_model_source = 'upstream'
      AND EXISTS (
          SELECT 1 FROM channel_model_pricing AS pricing
          WHERE pricing.channel_id = channel.id AND pricing.platform = 'openai'
            AND pricing.billing_mode = 'video' AND pricing.models ? 'seedance-2.5'
      )
), target_accounts AS (
    SELECT DISTINCT channel.id AS channel_id, account.id AS account_id, linked.group_id
    FROM target_channels AS channel
    JOIN channel_groups AS linked ON linked.channel_id = channel.id
    JOIN account_groups AS member ON member.group_id = linked.group_id
    JOIN accounts AS account ON account.id = member.account_id
    WHERE account.platform = 'openai' AND account.type = 'apikey' AND account.deleted_at IS NULL
      AND account.credentials->'openai_capabilities' ? 'seedance_newapi'
      AND account.credentials->'model_mapping'->>'seedance-2.5' = 'seedance-2.5'
), target_rules AS (
    SELECT rule.id
    FROM channel_account_stats_pricing_rules AS rule
    WHERE EXISTS (
        SELECT 1 FROM target_accounts AS account
        WHERE account.channel_id = rule.channel_id
          AND (account.account_id = ANY(rule.account_ids) OR account.group_id = ANY(rule.group_ids))
    ) AND EXISTS (
        SELECT 1 FROM channel_account_stats_model_pricing AS pricing
        WHERE pricing.rule_id = rule.id AND pricing.platform = 'openai'
          AND pricing.billing_mode = 'video' AND pricing.models ? 'seedance-2.5'
    )
), provisionable_accounts AS (
    SELECT DISTINCT account.channel_id, account.account_id
    FROM target_accounts AS account
    JOIN channel_account_stats_pricing_rules AS rule ON rule.channel_id = account.channel_id
        AND (account.account_id = ANY(rule.account_ids) OR account.group_id = ANY(rule.group_ids))
    JOIN target_rules ON target_rules.id = rule.id
), rates(tier, sale, cost, sort_order) AS (
    VALUES ('720p', 0.68, 0.39, 0),
           ('1080p', 1.68, 1.04, 1),
           ('4k', 2.52, 1.56, 2)
), sale_cards AS (
    INSERT INTO channel_model_pricing (channel_id, platform, models, billing_mode)
    SELECT DISTINCT account.channel_id, 'openai', '["seedance-2.6"]'::jsonb, 'video'
    FROM provisionable_accounts AS account
    WHERE NOT EXISTS (
        SELECT 1 FROM channel_model_pricing AS pricing
        WHERE pricing.channel_id = account.channel_id AND pricing.platform = 'openai'
          AND pricing.models ? 'seedance-2.6'
    )
    RETURNING id
), cost_cards AS (
    INSERT INTO channel_account_stats_model_pricing (rule_id, platform, models, billing_mode)
    SELECT rule.id, 'openai', '["seedance-2.6"]'::jsonb, 'video'
    FROM target_rules AS rule
    WHERE NOT EXISTS (
        SELECT 1 FROM channel_account_stats_model_pricing AS pricing
        WHERE pricing.rule_id = rule.id AND pricing.platform = 'openai' AND pricing.models ? 'seedance-2.6'
    )
    RETURNING id
), sale_tiers AS (
    INSERT INTO channel_pricing_intervals (pricing_id, tier_label, per_request_price, sort_order)
    SELECT card.id, rates.tier, rates.sale, rates.sort_order
    FROM sale_cards AS card CROSS JOIN rates
), cost_tiers AS (
    INSERT INTO channel_account_stats_pricing_intervals (pricing_id, tier_label, per_request_price, sort_order)
    SELECT card.id, rates.tier, rates.cost, rates.sort_order
    FROM cost_cards AS card CROSS JOIN rates
), updated_accounts AS (
    UPDATE accounts AS account
    SET credentials = jsonb_set(credentials, '{model_mapping}',
            (credentials->'model_mapping') || '{"seedance-2.6":"seedance-2.6"}'::jsonb),
        updated_at = now()
    WHERE account.id IN (SELECT account_id FROM provisionable_accounts)
      AND NOT (credentials->'model_mapping' ? 'seedance-2.6')
    RETURNING id
)
INSERT INTO scheduler_outbox (event_type, account_id)
SELECT 'account_changed', id FROM updated_accounts;
