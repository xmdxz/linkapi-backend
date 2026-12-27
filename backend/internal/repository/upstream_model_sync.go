package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *accountRepository) SaveUpstreamModelCatalog(ctx context.Context, a *service.Account, snapshot map[string]any) (bool, error) {
	credentials, err := json.Marshal(a.Credentials)
	if err != nil {
		return false, err
	}
	previous, err := json.Marshal(a.Extra[service.UpstreamModelSyncCatalogKey])
	if err != nil {
		return false, err
	}
	data, err := json.Marshal(map[string]any{service.UpstreamModelSyncCatalogKey: snapshot})
	if err != nil {
		return false, err
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	baseCtx := ctx
	ctx = dbent.NewTxContext(ctx, tx)
	client := tx.Client()
	result, err := client.ExecContext(ctx, `UPDATE accounts SET extra=COALESCE(extra,'{}'::jsonb)||$1::jsonb
 WHERE id=$2 AND deleted_at IS NULL AND status='active' AND schedulable AND platform='openai' AND type='apikey'
 AND credentials=$3::jsonb AND proxy_id IS NOT DISTINCT FROM $4::bigint
 AND extra->'upstream_model_sync_enabled'='true'::jsonb
 AND COALESCE(extra->'upstream_model_sync_catalog','null'::jsonb)=$5::jsonb`, string(data), a.ID, string(credentials), a.ProxyID, string(previous))
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	old, _ := a.Extra[service.UpstreamModelSyncCatalogKey].(map[string]any)
	changed := service.UpstreamModelCatalogMembershipChanged(old, snapshot)
	if changed {
		if err = enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &a.ID, nil, nil); err != nil {
			return false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	if changed {
		r.syncSchedulerAccountSnapshot(baseCtx, a.ID)
	}
	return true, nil
}

func (r *channelRepository) AppendUpstreamModelPricing(ctx context.Context, ch *service.Channel, a *service.Account, candidates []service.ChannelModelPricing, email string) (bool, error) {
	changed := false
	err := r.runInTx(ctx, func(tx *sql.Tx) error {
		// Serialize with the ordinary channel edit/replace transaction. Do not write
		// on top of a newer manual revision (including source or group changes).
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM channels WHERE id=$1 AND updated_at=$2 AND status='active' FOR UPDATE`, ch.ID, ch.UpdatedAt).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		credentials, err := json.Marshal(a.Credentials)
		if err != nil {
			return err
		}
		catalog, err := json.Marshal(a.Extra[service.UpstreamModelSyncCatalogKey])
		if err != nil {
			return err
		}
		var current int64
		err = tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id=$1 AND status='active' AND schedulable AND deleted_at IS NULL
    AND credentials=$2::jsonb AND extra->'upstream_model_sync_enabled'='true'::jsonb AND extra->'upstream_model_sync_catalog'=$3::jsonb
    AND EXISTS(SELECT 1 FROM account_groups ag JOIN channel_groups cg ON cg.group_id=ag.group_id WHERE ag.account_id=accounts.id AND cg.channel_id=$4) FOR SHARE`, a.ID, string(credentials), string(catalog), ch.ID).Scan(&current)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT platform, models FROM channel_model_pricing WHERE channel_id=$1`, ch.ID)
		if err != nil {
			return err
		}
		var existing []service.ChannelModelPricing
		for rows.Next() {
			var p service.ChannelModelPricing
			var models []byte
			if err = rows.Scan(&p.Platform, &models); err == nil {
				err = json.Unmarshal(models, &p.Models)
			}
			if err != nil {
				_ = rows.Close()
				return err
			}
			existing = append(existing, p)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
		var inserted []service.ChannelModelPricing
		for _, p := range candidates {
			if len(p.Models) != 1 || service.HasOpenAIChannelPricing(existing, p.Models[0]) {
				continue
			}
			p.ChannelID = ch.ID
			if err = createModelPricingExec(ctx, tx, &p); err != nil {
				return err
			}
			existing = append(existing, p)
			inserted = append(inserted, p)
		}
		if len(inserted) == 0 {
			return nil
		}
		if _, err = tx.ExecContext(ctx, `UPDATE channels SET updated_at=NOW() WHERE id=$1`, ch.ID); err != nil {
			return err
		}
		payload, err := json.Marshal(inserted)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO channel_model_pricing_notices (email, channel_name, pricing) VALUES ($1,$2,$3::jsonb)`, email, name, string(payload))
		changed = err == nil
		return err
	})
	return changed && err == nil, err
}

func (r *channelRepository) PendingModelPricingNotices(ctx context.Context) ([]service.ModelPricingSyncNotice, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id,email,channel_name,pricing FROM channel_model_pricing_notices WHERE sent_at IS NULL ORDER BY last_attempt_at NULLS FIRST, id LIMIT 6`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []service.ModelPricingSyncNotice
	for rows.Next() {
		var item service.ModelPricingSyncNotice
		var payload []byte
		if err = rows.Scan(&item.ID, &item.Email, &item.Channel, &payload); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(payload, &item.Pricing); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *channelRepository) MarkModelPricingNoticeSent(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE channel_model_pricing_notices SET sent_at=NOW() WHERE id=$1 AND sent_at IS NULL`, id)
	return err
}

func (r *channelRepository) MarkModelPricingNoticeAttemptFailed(ctx context.Context, id int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE channel_model_pricing_notices SET last_attempt_at=NOW() WHERE id=$1 AND sent_at IS NULL`, id)
	return err
}
