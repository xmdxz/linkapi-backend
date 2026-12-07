package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

type canvasImageResults struct{ db *sql.DB }

func NewCanvasImageResults(db *sql.DB) service.CanvasImageResultStore {
	return &canvasImageResults{db: db}
}

func (s *canvasImageResults) Create(ctx context.Context, task *service.ImageTaskRecord, retain time.Time) (*service.ImageTaskRecord, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(226591188, 259)`); err != nil {
		return nil, false, err
	}
	existing, err := readCanvasTask(ctx, tx, task.ID)
	if err == nil {
		return existing, false, nil
	}
	if !errors.Is(err, service.ErrImageTaskNotFound) {
		return nil, false, err
	}
	encoded, err := json.Marshal(task)
	if err != nil {
		return nil, false, err
	}
	inserted, err := tx.ExecContext(ctx, `INSERT INTO canvas_image_results (task_id, expires_at, task, lease_until, retain_until)
		SELECT $1, $2, $3::jsonb, now()+interval '90 seconds', $4 WHERE
		(SELECT COALESCE(SUM(CASE WHEN result IS NOT NULL THEN octet_length(result) ELSE 67108864 END), 0)
		 FROM canvas_image_results WHERE expires_at > now() AND (result IS NOT NULL OR lease_until > now() OR task IS NULL)) + 67108864 <= 1073741824`,
		task.ID, time.Unix(task.ExpiresAt, 0), string(encoded), retain)
	if err != nil {
		return nil, false, err
	}
	count, err := inserted.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if count != 1 {
		return nil, false, service.ErrCanvasImageResultCapacity
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return task, true, nil
}

type canvasTaskQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readCanvasTask(ctx context.Context, query canvasTaskQuery, id string) (*service.ImageTaskRecord, error) {
	var encoded []byte
	var interrupted bool
	err := query.QueryRowContext(ctx, `SELECT task, COALESCE(lease_until <= now() OR expires_at <= now(), false)
		FROM canvas_image_results WHERE task_id=$1 AND task IS NOT NULL AND retain_until > now()`, id).Scan(&encoded, &interrupted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrImageTaskNotFound
	}
	if err != nil {
		return nil, err
	}
	var task service.ImageTaskRecord
	if err := json.Unmarshal(encoded, &task); err != nil {
		return nil, err
	}
	if interrupted && task.Status == service.ImageTaskStatusProcessing {
		task.Status, task.HTTPStatus = service.ImageTaskStatusFailed, 409
		task.Error = json.RawMessage(`{"type":"canvas_image_interrupted","message":"生成任务已中断，可能已提交给上游。请先检查用量记录，再决定是否重新生成。"}`)
	}
	return &task, nil
}

func (s *canvasImageResults) State(ctx context.Context, id string) (*service.ImageTaskRecord, error) {
	return readCanvasTask(ctx, s.db, id)
}

func (s *canvasImageResults) Finish(ctx context.Context, task *service.ImageTaskRecord, result json.RawMessage) error {
	encoded, err := json.Marshal(task)
	if err != nil {
		return err
	}
	updated, err := s.db.ExecContext(ctx, `UPDATE canvas_image_results SET result=$2, expires_at=$3, task=$4::jsonb, lease_until=NULL
		WHERE task_id=$1 AND lease_until > now() AND expires_at > now()`, task.ID, []byte(result), time.Unix(task.ExpiresAt, 0), string(encoded))
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err == nil && count != 1 {
		return service.ErrCanvasImageResultExpired
	}
	return err
}

func (s *canvasImageResults) Renew(ctx context.Context, id string) error {
	updated, err := s.db.ExecContext(ctx, `UPDATE canvas_image_results SET lease_until=now()+interval '90 seconds'
		WHERE task_id=$1 AND lease_until > now() AND expires_at > now()`, id)
	if err != nil {
		return err
	}
	count, err := updated.RowsAffected()
	if err == nil && count != 1 {
		return service.ErrCanvasImageResultExpired
	}
	return err
}

func (s *canvasImageResults) Result(ctx context.Context, id string) (json.RawMessage, error) {
	var result []byte
	err := s.db.QueryRowContext(ctx, `SELECT result FROM canvas_image_results
		WHERE task_id = $1 AND expires_at > now() AND result IS NOT NULL`, id).Scan(&result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrCanvasImageResultExpired
	}
	return result, err
}

func (s *canvasImageResults) Ack(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE canvas_image_results SET result=NULL WHERE task_id=$1 AND result IS NOT NULL AND lease_until IS NULL`, id)
	return err
}

func (s *canvasImageResults) CleanupExpired(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE canvas_image_results SET result=NULL WHERE task IS NOT NULL AND result IS NOT NULL AND expires_at <= now()`); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM canvas_image_results WHERE COALESCE(retain_until, expires_at) <= now()`)
	return err
}

func StartCanvasImageResultCleanup(store service.CanvasImageResultStore) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			run, stop := context.WithTimeout(ctx, 10*time.Second)
			err := store.CleanupExpired(run)
			stop()
			if err != nil && ctx.Err() == nil {
				logger.L().Warn("canvas_image.cleanup_failed", zap.Error(err))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
