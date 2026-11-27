package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const seedancePendingKey = "seedance:{videos}:pending"

func seedanceRecordKey(id string) string { return "seedance:{videos}:task:" + id }
func seedanceReservationsKey(id int64) string {
	return "seedance:{videos}:reservations:" + strconv.FormatInt(id, 10)
}

type seedanceTaskStore struct {
	rdb *redis.Client
}

func NewSeedanceTaskStore(rdb *redis.Client) service.SeedanceTaskStore {
	return &seedanceTaskStore{rdb: rdb}
}

func (s *seedanceTaskStore) Get(ctx context.Context, id string) (*service.SeedanceTask, error) {
	return getSeedanceTask(ctx, s.rdb, seedanceRecordKey(id))
}

func getSeedanceTask(ctx context.Context, reader redis.Cmdable, key string) (*service.SeedanceTask, error) {
	raw, err := reader.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var task service.SeedanceTask
	if err := json.Unmarshal(raw, &task); err != nil {
		return nil, err
	}
	return &task, nil
}

func (s *seedanceTaskStore) Create(ctx context.Context, task *service.SeedanceTask, next time.Time, check func(context.Context, map[string]int64) error) (*service.SeedanceTask, error) {
	record := seedanceRecordKey(task.ID)
	funds := seedanceReservationsKey(task.UserID)
	for range 8 {
		var existing *service.SeedanceTask
		err := s.rdb.Watch(ctx, func(tx *redis.Tx) error {
			var err error
			existing, err = getSeedanceTask(ctx, tx, record)
			if err != nil || existing != nil {
				return err
			}
			total, err := seedanceReservations(ctx, tx, funds, task)
			if err != nil {
				return err
			}
			if err := check(ctx, total); err != nil {
				return err
			}
			for field, amount := range total {
				if amount > math.MaxInt64-task.ReservedUnits {
					return service.ErrSeedanceQuota
				}
				total[field] = amount + task.ReservedUnits
			}
			task.Revision = 1
			raw, err := json.Marshal(task)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				saveSeedanceTask(ctx, pipe, task.ID, record, raw, next)
				if task.ReservedUnits > 0 {
					writeSeedanceReservations(ctx, pipe, funds, total)
				}
				return nil
			})
			return err
		}, record, funds)
		if !errors.Is(err, redis.TxFailedErr) {
			return existing, err
		}
	}
	return nil, service.ErrSeedanceUnavailable
}

func (s *seedanceTaskStore) Update(ctx context.Context, task *service.SeedanceTask, next time.Time) error {
	record := seedanceRecordKey(task.ID)
	funds := seedanceReservationsKey(task.UserID)
	keys := []string{record, funds}
	upstream := ""
	if task.UpstreamID != "" {
		upstream = "seedance:{videos}:upstream:" + strconv.FormatInt(task.AccountID, 10) + ":" + task.UpstreamID
		keys = append(keys, upstream)
	}
	for range 8 {
		err := s.rdb.Watch(ctx, func(tx *redis.Tx) error {
			previous, err := getSeedanceTask(ctx, tx, record)
			if err != nil {
				return err
			}
			if previous == nil || previous.Revision != task.Revision {
				return service.ErrSeedanceConflict
			}
			bind := upstream != "" && previous.UpstreamID == ""
			if bind {
				id, err := tx.Get(ctx, upstream).Result()
				if err != nil && !errors.Is(err, redis.Nil) {
					return err
				}
				if id != "" && id != task.ID {
					return service.ErrSeedanceConflict
				}
			}
			updated := *task
			updated.Revision++
			var total map[string]int64
			if previous.ReservedUnits > 0 && (updated.Status == "completed" || updated.Status == "failed" || updated.Status == "cancelled") {
				total, err = seedanceReservations(ctx, tx, funds, task)
				if err != nil {
					return err
				}
				for field, amount := range total {
					if amount < previous.ReservedUnits {
						return errors.New("invalid Seedance reservation")
					}
					total[field] = amount - previous.ReservedUnits
				}
				updated.ReservedUnits = 0
			}
			raw, err := json.Marshal(updated)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
				saveSeedanceTask(ctx, pipe, task.ID, record, raw, next)
				if bind {
					pipe.Set(ctx, upstream, task.ID, 0)
				}
				writeSeedanceReservations(ctx, pipe, funds, total)
				return nil
			})
			if err == nil {
				*task = updated
			}
			return err
		}, keys...)
		if !errors.Is(err, redis.TxFailedErr) {
			return err
		}
	}
	return service.ErrSeedanceUnavailable
}

func seedanceReservations(ctx context.Context, tx *redis.Tx, key string, task *service.SeedanceTask) (map[string]int64, error) {
	fields := []string{task.FundingField(), task.KeyField()}
	values, err := tx.HMGet(ctx, key, fields...).Result()
	if err != nil {
		return nil, err
	}
	total := make(map[string]int64, len(fields))
	for i, value := range values {
		var parsed int64
		if value != nil {
			parsed, err = strconv.ParseInt(value.(string), 10, 64)
			if err != nil || parsed < 0 {
				return nil, errors.New("invalid Seedance reservation")
			}
		}
		total[fields[i]] = parsed
	}
	return total, nil
}

func writeSeedanceReservations(ctx context.Context, pipe redis.Pipeliner, key string, reservations map[string]int64) {
	for field, amount := range reservations {
		if amount == 0 {
			pipe.HDel(ctx, key, field)
		} else {
			pipe.HSet(ctx, key, field, amount)
		}
	}
}

func saveSeedanceTask(ctx context.Context, pipe redis.Pipeliner, id, record string, raw []byte, next time.Time) {
	pipe.Set(ctx, record, raw, 0)
	if next.IsZero() {
		pipe.ZRem(ctx, seedancePendingKey, id)
	} else {
		pipe.ZAdd(ctx, seedancePendingKey, redis.Z{Score: float64(next.UnixMilli()), Member: id})
	}
}

func (s *seedanceTaskStore) Due(ctx context.Context, now time.Time, count int64) ([]string, error) {
	return s.rdb.ZRangeByScore(ctx, seedancePendingKey, &redis.ZRangeBy{Min: "-inf", Max: strconv.FormatInt(now.UnixMilli(), 10), Count: count}).Result()
}

var releaseSeedanceLease = redis.NewScript(`
	if redis.call("GET", KEYS[1]) == ARGV[1] then
		return redis.call("DEL", KEYS[1])
	end
	return 0
`)

func (s *seedanceTaskStore) Lease(ctx context.Context, id string, ttl time.Duration) (func(), error) {
	key, token := "seedance:{videos}:lease:"+id, uuid.NewString()
	acquired, err := s.rdb.SetNX(ctx, key, token, ttl).Result()
	if err != nil || !acquired {
		return nil, err
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = releaseSeedanceLease.Run(releaseCtx, s.rdb, []string{key}, token).Err()
	}, nil
}
