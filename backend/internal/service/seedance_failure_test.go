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
	upstream := &grokMediaContentUpstreamStub{response: grokMediaContentStatusResponse(`{"error":{"code":"model_not_found","message":"所选模型不可用，请检查 POST /v1/videos。 https://private.example/file?token=secret"}}`)}
	upstream.response.StatusCode = http.StatusServiceUnavailable
	svc := &SeedanceService{gateway: &OpenAIGatewayService{httpUpstream: upstream}}
	response, status, err := svc.jsonRequest(context.Background(), account, account.GetCredential("base_url"), http.MethodPost, nil)
	require.NoError(t, err)
	task := &SeedanceTask{ID: SeedanceTaskPrefix + "rejected"}
	svc.applySubmissionResponse(task, response, status, err)
	require.Equal(t, "failed", task.Status)
	require.False(t, task.CompletedAt.IsZero())
	entry := task.upstreamSubmissionErrorLog()
	require.Equal(t, task.ID, entry.RequestID)
	require.Equal(t, http.StatusServiceUnavailable, *entry.UpstreamStatusCode)
	require.Equal(t, "model_not_found", *entry.UpstreamErrorDetail)
	require.Contains(t, entry.ErrorBody, `"phase":"submit"`)
	require.Contains(t, entry.ErrorMessage, "所选模型不可用，请检查 POST /v1/videos。")
	require.NotContains(t, entry.ErrorBody, "private.example")
	require.NotContains(t, entry.ErrorBody, "secret")
}

func TestSeedanceSubmissionUncertainRecordsErrorWithoutQuery(t *testing.T) {
	for _, tt := range []struct {
		name     string
		response seedanceResponse
		status   int
		err      error
		message  string
	}{
		{name: "bad gateway", status: 502, response: seedanceResponse{errorCode: "provider_busy", errorMessage: "provider busy"}, message: "provider busy"},
		{name: "service unavailable", status: 503, message: "视频提交结果待核实，上游未提供可公开的具体原因。"},
		{name: "gateway timeout", status: 504, message: "视频提交结果待核实，上游未提供可公开的具体原因。"},
		{name: "connection timeout", err: context.DeadlineExceeded, message: "deadline exceeded"},
		{name: "malformed response", status: 200, err: ErrSeedanceUnavailable, message: "视频提交结果待核实，上游未提供可公开的具体原因。"},
		{name: "acceptance needs confirmation", status: 429, response: seedanceResponse{errorCode: "request_already_accepted", errorMessage: "查原任务"}, message: "查原任务"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			store := &seedanceFailureTestStore{task: SeedanceTask{ID: SeedanceTaskPrefix + "uncertain", ReservedUnits: 100}}
			recorder := &seedanceFailureTestRecorder{err: errors.New("ops temporarily unavailable")}
			svc := &SeedanceService{store: store, ops: recorder}
			store.next = svc.applySubmissionResponse(&store.task, tt.response, tt.status, tt.err)
			require.Equal(t, "submission_unknown", store.task.Status)
			require.Empty(t, store.task.UpstreamID)
			require.EqualValues(t, 100, store.task.ReservedUnits)
			require.True(t, store.task.CompletedAt.IsZero())
			// The worker reads this record from Redis, including the saved diagnostic.
			data, err := json.Marshal(store.task)
			require.NoError(t, err)
			store.task = SeedanceTask{}
			require.NoError(t, json.Unmarshal(data, &store.task))
			require.False(t, store.next.IsZero())
			require.NoError(t, svc.poll(ctx, store.task.ID))
			require.False(t, store.next.IsZero())
			recorder.err = nil
			require.NoError(t, svc.poll(ctx, store.task.ID))
			require.True(t, store.next.IsZero())
			require.True(t, store.task.SubmissionFailure.Recorded)
			require.Len(t, recorder.entries, 2)
			require.Equal(t, tt.message, recorder.entries[1].ErrorMessage)
			require.Equal(t, OpsErrorSourceUpstreamTaskSubmit, recorder.entries[1].ErrorSource)
		})
	}
}

func TestSeedancePollUsesProviderStatusBeforeTerminalStatus(t *testing.T) {
	account := seedanceTestAccount()
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{
		grokMediaContentStatusResponse(`{"id":"original","status":"in_progress","provider_status":"submission_unknown","diagnostic":{"code":"submission_pending"}}`),
		grokMediaContentStatusResponse(`{"id":"original","status":"failed","provider_status":"submission_unknown","error":{"code":"provider_fault","message":"视频参数不受支持"}}`),
	}}
	store := &seedanceFailureTestStore{task: SeedanceTask{
		Status: "queued", ID: SeedanceTaskPrefix + "original", UpstreamID: "original",
		AccountID: account.ID, BaseURL: account.GetCredential("base_url"),
	}}
	svc := &SeedanceService{store: store, gateway: &OpenAIGatewayService{
		accountRepo: seedanceFailureTestAccounts{account: account}, httpUpstream: upstream,
	}}
	require.NoError(t, svc.poll(context.Background(), store.task.ID))
	require.Equal(t, "submission_unknown", store.task.Status)
	require.Equal(t, "original", store.task.UpstreamID)
	require.False(t, store.next.IsZero())
	require.NoError(t, svc.poll(context.Background(), store.task.ID))
	require.Equal(t, "failed", store.task.Status)
	code, message := store.task.PublicFailure("fallback")
	require.Equal(t, "provider_fault", code)
	require.Equal(t, "视频参数不受支持", message)
}
