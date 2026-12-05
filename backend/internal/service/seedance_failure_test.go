//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type seedanceFailureTestStore struct {
	SeedanceTaskStore
	task SeedanceTask
	next time.Time
}

func (s *seedanceFailureTestStore) Get(context.Context, string) (*SeedanceTask, error) {
	task := s.task
	return &task, nil
}

func (s *seedanceFailureTestStore) Lease(context.Context, string, time.Duration) (func(), error) {
	return func() {}, nil
}

func (s *seedanceFailureTestStore) Update(_ context.Context, task *SeedanceTask, next time.Time) error {
	s.task, s.next = *task, next
	return nil
}

type seedanceFailureTestAccounts struct {
	AccountRepository
	account *Account
}

func (s seedanceFailureTestAccounts) GetByID(context.Context, int64) (*Account, error) {
	return s.account, nil
}

type seedanceFailureTestRecorder struct {
	entries []*OpsInsertErrorLogInput
	err     error
}

func (s *seedanceFailureTestRecorder) RecordError(_ context.Context, entry *OpsInsertErrorLogInput) error {
	s.entries = append(s.entries, entry)
	return s.err
}

func TestSeedanceUpstreamFailureOnSuccessfulPoll(t *testing.T) {
	ctx := context.Background()
	account := seedanceTestAccount()
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
		grokMediaContentStatusResponse(`{"id":"upstream_task","status":"failed","error":{"code":"video_generation_failed"},"diagnostic":{"code":"output_content_rejected","message":"private token"}}`),
	}}
	store := &seedanceFailureTestStore{task: SeedanceTask{
		Status: "queued", ID: SeedanceTaskPrefix + "failed", UpstreamID: "upstream_task",
		AccountID: account.ID, BaseURL: account.GetCredential("base_url"), Model: "seedance-2.0-fast-seconds",
	}}
	recorder := &seedanceFailureTestRecorder{err: errors.New("ops temporarily unavailable")}
	svc := &SeedanceService{store: store, ops: recorder,
		gateway: &OpenAIGatewayService{accountRepo: seedanceFailureTestAccounts{account: account}, httpUpstream: upstream},
	}
	require.NoError(t, svc.poll(ctx, store.task.ID))
	require.Equal(t, "failed", store.task.Status)
	require.False(t, store.next.IsZero())
	require.Equal(t, "output_content_rejected", store.task.Failure.Code)
	require.NoError(t, svc.poll(ctx, store.task.ID))
	require.False(t, store.next.IsZero(), "ops failure must leave the terminal task queued for retry")
	recorder.err = nil
	require.NoError(t, svc.poll(ctx, store.task.ID))
	require.True(t, store.next.IsZero())
	require.Len(t, upstream.requests, 1, "retrying the log must not poll the provider again")
	require.Len(t, recorder.entries, 2)
	for _, entry := range recorder.entries {
		require.Equal(t, store.task.ID, entry.RequestID)
		require.Equal(t, http.StatusUnprocessableEntity, entry.StatusCode)
		require.Nil(t, entry.UpstreamStatusCode, "the error list must display the task failure, not polling HTTP 200")
		require.Contains(t, entry.ErrorBody, `"task_response_http_status":200`)
		require.Equal(t, "output_content_rejected", *entry.UpstreamErrorDetail)
		require.NotContains(t, entry.ErrorBody, "private token")
		require.True(t, entry.IsBusinessLimited)
	}
}

func TestSeedanceUpstreamRejectionDecodesErrorBody(t *testing.T) {
	account := seedanceTestAccount()
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"error":{"code":"reference_access_denied","message":"private URL"}}`)}
	upstream.response.StatusCode = http.StatusBadRequest
	svc := &SeedanceService{gateway: &OpenAIGatewayService{httpUpstream: upstream}}
	response, status, err := svc.jsonRequest(context.Background(), account, account.GetCredential("base_url"), http.MethodPost, nil)
	require.NoError(t, err)
	task := &SeedanceTask{}
	svc.markUpstreamFailure(task, response, "failed", status)
	entry := task.upstreamFailureLog()
	require.Equal(t, http.StatusBadRequest, entry.StatusCode)
	require.Equal(t, "reference_access_denied", *entry.UpstreamErrorDetail)
	require.NotContains(t, entry.ErrorBody, "private URL")
	response.Error = json.RawMessage(`{"code":"unknown-secret","message":"private URL"}`)
	svc.markUpstreamFailure(task, response, "failed", status)
	require.NotContains(t, task.upstreamFailureLog().ErrorBody, "unknown-secret")
}
