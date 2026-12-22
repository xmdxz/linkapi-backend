package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type asyncImageMemoryStore struct {
	mu    sync.RWMutex
	tasks map[string]*service.ImageTaskRecord
}

func (s *asyncImageMemoryStore) Save(_ context.Context, task *service.ImageTaskRecord, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	s.tasks[task.ID] = &copy
	return nil
}

func (s *asyncImageMemoryStore) CompareAndSwap(_ context.Context, before, after *service.ImageTaskRecord, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !reflect.DeepEqual(s.tasks[before.ID], before) {
		return false, nil
	}
	next := *after
	next.Result = append(json.RawMessage(nil), after.Result...)
	next.Error = append(json.RawMessage(nil), after.Error...)
	s.tasks[before.ID] = &next
	return true, nil
}

func (s *asyncImageMemoryStore) Get(_ context.Context, id string) (*service.ImageTaskRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	task := s.tasks[id]
	if task == nil {
		return nil, service.ErrImageTaskNotFound
	}
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	return &copy, nil
}

func (s *asyncImageMemoryStore) SaveIfAbsent(_ context.Context, task *service.ImageTaskRecord, _ time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks[task.ID] != nil {
		return false, nil
	}
	copy := *task
	s.tasks[task.ID] = &copy
	return true, nil
}

type canvasResultFixture struct {
	mu      sync.Mutex
	tasks   map[string]*service.ImageTaskRecord
	leases  map[string]time.Time
	results map[string]json.RawMessage
}

func (s *canvasResultFixture) Create(_ context.Context, task *service.ImageTaskRecord, _ time.Time) (*service.ImageTaskRecord, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing := s.tasks[task.ID]; existing != nil {
		return cloneCanvasTask(existing), false, nil
	}
	s.tasks[task.ID] = cloneCanvasTask(task)
	s.leases[task.ID] = time.Now().Add(90 * time.Second)
	return cloneCanvasTask(task), true, nil
}

func (s *canvasResultFixture) State(_ context.Context, id string) (*service.ImageTaskRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task := s.tasks[id]
	if task == nil {
		return nil, service.ErrImageTaskNotFound
	}
	return cloneCanvasTask(task), nil
}

func (s *canvasResultFixture) Result(_ context.Context, id string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if result := s.results[id]; result != nil {
		return append(json.RawMessage(nil), result...), nil
	}
	return nil, service.ErrCanvasImageResultExpired
}

func (s *canvasResultFixture) Finish(_ context.Context, task *service.ImageTaskRecord, result json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks[task.ID] == nil {
		return service.ErrCanvasImageResultExpired
	}
	s.tasks[task.ID] = cloneCanvasTask(task)
	delete(s.leases, task.ID)
	if result != nil {
		s.results[task.ID] = append(json.RawMessage(nil), result...)
	}
	return nil
}

func (s *canvasResultFixture) Renew(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tasks[id] == nil {
		return service.ErrCanvasImageResultExpired
	}
	s.leases[id] = time.Now().Add(90 * time.Second)
	return nil
}

func (s *canvasResultFixture) Ack(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.results, id)
	return nil
}

func (s *canvasResultFixture) CleanupExpired(context.Context) error { return nil }

func cloneCanvasTask(task *service.ImageTaskRecord) *service.ImageTaskRecord {
	copy := *task
	copy.Result = append(json.RawMessage(nil), task.Result...)
	copy.Error = append(json.RawMessage(nil), task.Error...)
	return &copy
}

func TestCanvasAsyncImageSubmitsOnceAndPollsOriginalTask(t *testing.T) {
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	canvasResults := &canvasResultFixture{tasks: make(map[string]*service.ImageTaskRecord), leases: make(map[string]time.Time), results: make(map[string]json.RawMessage)}
	tasks.SetCanvasResultStore(canvasResults)
	started := make(chan string, 2)
	release := make(chan struct{})
	var releaseOnce sync.Once
	finish := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(finish)
	const safetyMessage = "The generated images appear to be unsafe. Try modifying the prompts or the seeds."
	h := &AsyncImageHandler{tasks: tasks, execute: func(_ string, c *gin.Context) {
		started <- c.GetString(canvasImageTaskModelKey) + " " + c.Request.URL.Path
		<-release
		c.JSON(http.StatusUnavailableForLegalReasons, gin.H{"error": gin.H{"type": "invalid_request_error", "message": safetyMessage}})
	}}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		group := &service.Group{ID: 5, Platform: service.PlatformOpenAI, AllowImageGeneration: true}
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: 9, UserID: 7, Group: group, GroupID: &group.ID})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 7})
	})
	const base = "/api/v1/canvas/workbench/accounts/7/groups/5/v1/images/"
	router.POST("/api/v1/canvas/workbench/accounts/7/groups/:group/v1/images/edits/async", func(c *gin.Context) {
		h.SubmitCanvas(c, "gpt-image-2")
	})
	router.GET("/api/v1/canvas/workbench/accounts/7/groups/:group/v1/images/tasks/:task_id", h.BindCanvasTaskKey, h.GetCanvas)
	router.GET("/v1/images/tasks/:task_id", h.Get)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "test-operation")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		return response
	}
	const body = `{"model":"gpt-image-2","prompt":"fixture"}`
	first := request(http.MethodPost, base+"edits/async", body)
	require.Equal(t, http.StatusAccepted, first.Code, first.Body.String())
	poll := first.Header().Get("Location")
	require.True(t, strings.HasPrefix(poll, base+"tasks/imgtask_"))
	require.Equal(t, poll, request(http.MethodPost, base+"edits/async", body).Header().Get("Location"))
	require.Equal(t, http.StatusConflict, request(http.MethodPost, base+"edits/async", `{"prompt":"different"}`).Code)
	select {
	case got := <-started:
		require.Equal(t, "gpt-image-2 "+base+"edits", got)
	case <-time.After(time.Second):
		t.Fatal("background image task did not start")
	}
	status := request(http.MethodGet, poll, "")
	require.Equal(t, http.StatusOK, status.Code)
	require.Contains(t, status.Body.String(), `"status":"processing"`)
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, strings.Replace(poll, "/groups/5/", "/groups/6/", 1), "").Code)
	_, taskID, found := strings.Cut(poll, "/v1/images/tasks/")
	require.True(t, found)
	require.Equal(t, http.StatusNotFound, request(http.MethodGet, "/v1/images/tasks/"+taskID, "").Code)
	finish()
	require.Eventually(t, func() bool {
		result, err := tasks.GetCanvas(t.Context(), service.ImageTaskOwner{UserID: 7, APIKeyID: 9}, 5, taskID)
		return err == nil && result.Status == service.ImageTaskStatusFailed
	}, time.Second, 10*time.Millisecond)
	failed := request(http.MethodGet, poll, "")
	require.Equal(t, http.StatusOK, failed.Code)
	require.Contains(t, failed.Body.String(), `"http_status":451`)
	require.Contains(t, failed.Body.String(), safetyMessage)
	require.Empty(t, started)
}

func TestCanvasAsyncImageDeliversWithoutS3UntilAcknowledged(t *testing.T) {
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithOptions(store, time.Hour, time.Minute)
	canvasResults := &canvasResultFixture{tasks: make(map[string]*service.ImageTaskRecord), leases: make(map[string]time.Time), results: make(map[string]json.RawMessage)}
	tasks.SetCanvasResultStore(canvasResults)
	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	const id = "imgtask_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const output = `{"data":[{"b64_json":"AA=="},{"url":"https://example.test/image.png"}]}`
	_, created, err := tasks.CreateCanvas(t.Context(), owner, 5, id, "fixture")
	require.NoError(t, err)
	require.True(t, created)
	require.ErrorIs(t, tasks.AckCanvas(t.Context(), owner, 5, id), service.ErrImageTaskNotFound)
	require.NoError(t, tasks.CompleteCanvas(t.Context(), id, http.StatusOK, json.RawMessage(output)))
	_, err = store.Get(t.Context(), id)
	require.ErrorIs(t, err, service.ErrImageTaskNotFound)
	got, err := canvasResults.Result(t.Context(), id)
	require.NoError(t, err)
	require.JSONEq(t, output, string(got))
	for range 2 {
		delivered, err := tasks.GetCanvas(t.Context(), owner, 5, id)
		require.NoError(t, err)
		require.JSONEq(t, output, string(delivered.Result))
	}
	require.ErrorIs(t, tasks.AckCanvas(t.Context(), owner, 6, id), service.ErrImageTaskNotFound)
	require.ErrorIs(t, tasks.AckCanvas(t.Context(), service.ImageTaskOwner{UserID: 7, APIKeyID: 10}, 5, id), service.ErrImageTaskNotFound)
	handler := &AsyncImageHandler{tasks: tasks}
	router := gin.New()
	const route = "/api/v1/canvas/workbench/accounts/7/groups/"
	router.POST(route+":group/v1/images/tasks/:task_id/ack", func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: owner.UserID})
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{ID: owner.APIKeyID, UserID: owner.UserID})
	}, handler.BindCanvasTaskKey, handler.AckCanvas)
	for _, group := range []string{"6", "5", "5"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, route+group+"/v1/images/tasks/"+id+"/ack", nil))
		want := http.StatusNoContent
		if group == "6" {
			want = http.StatusNotFound
		}
		require.Equal(t, want, response.Code)
	}
	_, err = tasks.GetCanvas(t.Context(), owner, 5, id)
	require.ErrorIs(t, err, service.ErrCanvasImageResultExpired)
}

func TestAsyncImageHandlerSubmitAndPoll(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	release := make(chan struct{})
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		<-release
		c.JSON(http.StatusOK, gin.H{"created": 123, "data": []gin.H{{"url": "https://example.test/image.png"}}})
	}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`)).WithContext(requestCtx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.Equal(t, "3", w.Header().Get("Retry-After"))

	var accepted struct {
		TaskID  string `json:"task_id"`
		Status  string `json:"status"`
		PollURL string `json:"poll_url"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	require.Equal(t, service.ImageTaskStatusProcessing, accepted.Status)
	require.Equal(t, "/v1/images/tasks/"+accepted.TaskID, accepted.PollURL)
	require.Equal(t, accepted.PollURL, w.Header().Get("Location"))

	// The detached background request must survive completion of/cancellation
	// from the short submission request.
	cancelRequest()
	close(release)
	require.Eventually(t, func() bool {
		got, err := tasks.Get(context.Background(), service.ImageTaskOwner{UserID: 7, APIKeyID: 9}, accepted.TaskID)
		return err == nil && got.Status == service.ImageTaskStatusCompleted
	}, time.Second, 10*time.Millisecond)

	pollReq := httptest.NewRequest(http.MethodGet, accepted.PollURL, nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusOK, pollWriter.Code)
	require.Equal(t, "no-store", pollWriter.Header().Get("Cache-Control"))
	require.Empty(t, pollWriter.Header().Get("Retry-After"))
	require.Contains(t, pollWriter.Body.String(), "https://example.test/image.png")
}

// The background task runs after Submit has released the ingress reservation;
// it must still read its body and buffer under the shared budget, then return
// every byte it held.
func TestAsyncImageHandlerTaskUsesOwnBodyReservation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const budgetLimit = 1 << 20
	budget := pkghttputil.NewBodyMemoryBudget(budgetLimit)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
	requestBody := `{"model":"gpt-image-1","prompt":"cat"}`
	submitted := make(chan struct{})
	h := &AsyncImageHandler{tasks: tasks}
	h.execute = func(_ string, c *gin.Context) {
		<-submitted
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil || string(body) != requestBody {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": "read body failed"}})
			return
		}
		if err := pkghttputil.ReserveRequestBodyMemory(c.Request.Context(), 4096); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"message": err.Error()}})
			return
		}
		c.JSON(http.StatusOK, gin.H{"created": 123, "data": []gin.H{{"url": "https://example.test/image.png"}}})
	}

	router := gin.New()
	router.Use(middleware2.RequestBodyLimit(1<<20, budget))
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(requestBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusAccepted, w.Code)
	var accepted struct {
		TaskID string `json:"task_id"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	close(submitted) // Submit and its ingress release have completed.

	owner := service.ImageTaskOwner{UserID: 7, APIKeyID: 9}
	require.Eventually(t, func() bool {
		got, err := tasks.Get(context.Background(), owner, accepted.TaskID)
		return err == nil && got.Status != service.ImageTaskStatusProcessing
	}, time.Second, 10*time.Millisecond)
	got, err := tasks.Get(context.Background(), owner, accepted.TaskID)
	require.NoError(t, err)
	require.Equal(t, service.ImageTaskStatusCompleted, got.Status, "task error: %s", string(got.Error))

	require.Eventually(t, func() bool {
		ctx, release := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		defer release()
		return pkghttputil.ReserveRequestBodyMemory(ctx, budgetLimit) == nil
	}, time.Second, 10*time.Millisecond, "task must release its reservation")
}

// The retained body is charged before a task is created, so exhaustion is
// reported as retryable overload instead of an accepted task that cannot run.
// A body the request already holds moves to the task instead of being charged
// twice.
func TestAsyncImageHandlerSubmitRejectsWhenBodyCannotBeRetained(t *testing.T) {
	requestBody := `{"model":"gpt-image-1","prompt":"cat"}`
	for _, tt := range []struct {
		name          string
		chargeRequest bool
		want          int
	}{
		{name: "budget held by other requests", want: http.StatusServiceUnavailable},
		{name: "body already charged to the request", chargeRequest: true, want: http.StatusAccepted},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
			tasks := service.NewImageTaskServiceWithUploader(store, nil, time.Hour, time.Minute)
			h := &AsyncImageHandler{tasks: tasks}
			ran := make(chan struct{})
			h.execute = func(_ string, c *gin.Context) {
				if !tt.chargeRequest {
					t.Error("task must not run")
				}
				close(ran)
			}

			budget := pkghttputil.NewBodyMemoryBudget(int64(len(requestBody)))
			router := gin.New()
			router.Use(func(c *gin.Context) {
				groupID := int64(3)
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
					ID:      9,
					UserID:  7,
					GroupID: &groupID,
					Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
				})
				ctx, release := pkghttputil.WithRequestBodyMemoryBudget(c.Request.Context(), budget)
				defer release()
				c.Request = c.Request.WithContext(ctx)
				c.Request.Body = pkghttputil.NewPrereadBody([]byte(requestBody))
				if tt.chargeRequest {
					require.NoError(t, pkghttputil.ReserveRequestBodyMemory(ctx, int64(len(requestBody))))
				} else {
					// Another in-flight request holds all remaining capacity.
					other, releaseOther := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
					defer releaseOther()
					require.NoError(t, pkghttputil.ReserveRequestBodyMemory(other, int64(len(requestBody))))
				}
				c.Next()
			})
			router.POST("/v1/images/generations/async", h.Submit)

			req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(requestBody))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			require.Equal(t, tt.want, w.Code)
			if !tt.chargeRequest {
				require.Equal(t, "1", w.Header().Get("Retry-After"))
				require.Empty(t, store.tasks)
				return
			}
			select {
			case <-ran:
			case <-time.After(time.Second):
				t.Fatal("accepted task did not run")
			}
			require.Eventually(t, func() bool {
				ctx, release := pkghttputil.WithRequestBodyMemoryBudget(context.Background(), budget)
				defer release()
				return pkghttputil.ReserveRequestBodyMemory(ctx, int64(len(requestBody))) == nil
			}, time.Second, 10*time.Millisecond, "task must release the body it took over")
		})
	}
}

// When object storage is not configured the feature is fully disabled: the
// endpoints must return 404 without creating a task or writing to Redis.
func TestAsyncImageHandlerDisabledReturns404(t *testing.T) {
	gin.SetMode(gin.TestMode)
	store := &asyncImageMemoryStore{tasks: make(map[string]*service.ImageTaskRecord)}
	tasks := service.NewImageTaskServiceWithOptions(store, time.Hour, time.Minute) // enabled == false
	h := &AsyncImageHandler{tasks: tasks}

	router := gin.New()
	router.Use(func(c *gin.Context) {
		groupID := int64(3)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID:      9,
			UserID:  7,
			GroupID: &groupID,
			Group:   &service.Group{ID: groupID, Platform: service.PlatformOpenAI, AllowImageGeneration: true},
		})
		c.Next()
	})
	router.POST("/v1/images/generations/async", h.Submit)
	router.GET("/v1/images/tasks/:task_id", h.Get)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(`{"model":"gpt-image-1","prompt":"cat"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Contains(t, w.Body.String(), "not enabled")

	pollReq := httptest.NewRequest(http.MethodGet, "/v1/images/tasks/imgtask_missing", nil)
	pollWriter := httptest.NewRecorder()
	router.ServeHTTP(pollWriter, pollReq)
	require.Equal(t, http.StatusNotFound, pollWriter.Code)

	// No task was created / persisted.
	require.Empty(t, store.tasks)
}
