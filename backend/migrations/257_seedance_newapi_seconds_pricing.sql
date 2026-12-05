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
), rates(model, tier, sale, cost, sort_order) AS (
    VALUES ('seedance-2.0-seconds', '480p', 0.16, 0.13, 0),
           ('seedance-2.0-seconds', '720p', 0.35, 0.26, 1),
           ('seedance-2.0-fast-seconds', '480p', 0.07, 0.06, 0),
           ('seedance-2.0-fast-seconds', '720p', 0.11, 0.08, 1)
), models AS (
    SELECT DISTINCT model FROM rates
), sale_cards AS (
    INSERT INTO channel_model_pricing (channel_id, platform, models, billing_mode)
    SELECT DISTINCT account.channel_id, 'openai', jsonb_build_array(models.model), 'video'
    FROM target_accounts AS account CROSS JOIN models
    WHERE NOT EXISTS (
        SELECT 1 FROM channel_model_pricing AS pricing
        WHERE pricing.channel_id = account.channel_id AND pricing.platform = 'openai'
          AND pricing.models ? models.model
    )
    RETURNING id, models
), cost_cards AS (
    INSERT INTO channel_account_stats_model_pricing (rule_id, platform, models, billing_mode)
    SELECT rule.id, 'openai', jsonb_build_array(models.model), 'video'
    FROM target_rules AS rule CROSS JOIN models
    WHERE NOT EXISTS (
        SELECT 1 FROM channel_account_stats_model_pricing AS pricing
        WHERE pricing.rule_id = rule.id AND pricing.platform = 'openai' AND pricing.models ? models.model
    )
    RETURNING id, models
), sale_tiers AS (
    INSERT INTO channel_pricing_intervals (pricing_id, tier_label, per_request_price, sort_order)
    SELECT card.id, rates.tier, rates.sale, rates.sort_order
    FROM sale_cards AS card JOIN rates ON card.models->>0 = rates.model
), cost_tiers AS (
    INSERT INTO channel_account_stats_pricing_intervals (pricing_id, tier_label, per_request_price, sort_order)
    SELECT card.id, rates.tier, rates.cost, rates.sort_order
    FROM cost_cards AS card JOIN rates ON card.models->>0 = rates.model
), missing_mappings AS (
    SELECT account.id AS account_id, jsonb_object_agg(models.model, models.model) AS mapping
    FROM accounts AS account CROSS JOIN models
    WHERE account.id IN (SELECT target.account_id FROM target_accounts AS target)
      AND NOT (account.credentials->'model_mapping' ? models.model)
    GROUP BY account.id
), updated_accounts AS (
    UPDATE accounts AS account
    SET credentials = jsonb_set(account.credentials, '{model_mapping}',
            account.credentials->'model_mapping' || missing.mapping),
        updated_at = now()
    FROM missing_mappings AS missing WHERE account.id = missing.account_id
    RETURNING account.id
)
INSERT INTO scheduler_outbox (event_type, account_id)
SELECT 'account_changed', id FROM updated_accounts;
