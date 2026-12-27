package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// ReadQualityUsage uses the existing (account_id, created_at) index; no request payloads or credentials.
// A zero group key reads across groups for recovery. Caps bound reads even for very busy accounts.
func (r *usageLogRepository) ReadQualityUsage(ctx context.Context, keys []service.QualityUsageKey, since time.Time) (map[service.QualityUsageKey][]service.QualityUsageSample, error) {
	out := make(map[service.QualityUsageKey][]service.QualityUsageSample, len(keys))
	for start := 0; start < len(keys); start += 128 {
		batch := keys[start:min(start+128, len(keys))]
		accounts := make([]int64, len(batch))
		groups := make([]int64, len(batch))
		for i, key := range batch {
			accounts[i], groups[i] = key.AccountID, key.GroupID
		}
		rows, err := r.sql.QueryContext(ctx, `SELECT k.group_id,k.account_id,u.group_id,u.model,u.first_token_ms,u.input,u.cache_read_tokens,u.created_at
 FROM unnest($1::bigint[], $2::bigint[]) AS k(account_id,group_id)
 CROSS JOIN LATERAL (
 SELECT COALESCE(group_id,0) AS group_id, COALESCE(NULLIF(upstream_model,''),model) AS model,
 COALESCE(first_token_ms,0) AS first_token_ms,
 (input_tokens::bigint + cache_creation_tokens::bigint + cache_read_tokens::bigint) AS input,
 cache_read_tokens,created_at
 FROM usage_logs
 WHERE account_id=k.account_id AND created_at >= $3 AND (k.group_id=0 OR group_id=k.group_id)
 AND COALESCE(image_count,0)=0 AND COALESCE(billing_mode,'') IN ('','token')
 AND (COALESCE(first_token_ms,0)>0 OR cache_read_tokens>0 OR cache_creation_tokens>0)
 ORDER BY created_at DESC,id DESC LIMIT 500
 ) u ORDER BY k.group_id,k.account_id,u.created_at DESC`, pq.Array(accounts), pq.Array(groups), since)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var key service.QualityUsageKey
			var s service.QualityUsageSample
			if err = rows.Scan(&key.GroupID, &key.AccountID, &s.GroupID, &s.Model, &s.FirstMS, &s.Input, &s.Read, &s.At); err != nil {
				rows.Close()
				return nil, err
			}
			out[key] = append(out[key], s)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
