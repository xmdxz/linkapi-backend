package composeupdate

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type actionRoundTrip func(*http.Request) (*http.Response, error)

func (request actionRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return request(req)
}

func TestWorkflowHistorySkipsRunsCreatedBeforeCutoff(t *testing.T) {
	client := &http.Client{Transport: actionRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := `{"workflow_runs":[]}`
		switch req.URL.Path {
		case "/actions/workflows/custom-release.yml/runs":
			body = `{"workflow_runs":[
				{"id":11,"run_attempt":2,"head_branch":"v0.2.26-c.1.1","event":"push","status":"completed","conclusion":"success","created_at":"2026-11-29T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"},
				{"id":12,"run_attempt":1,"head_branch":"v0.2.26-c.1.1","event":"push","status":"completed","conclusion":"success","created_at":"2026-11-30T00:00:00Z"}]}`
		case "/actions/runs/11/attempts/2/jobs":
			t.Error("old workflow must be skipped before fetching jobs")
		case "/actions/runs/12/attempts/1/jobs":
			body = `{"jobs":[]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	discovery := releaseDiscovery{client: client, base: "https://api.github.com"}
	agent, _, _ := testAgent(t)
	since := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	if err := discovery.workflowHistory(context.Background(), "example/linkapi-backend", since, agent.recordEvents); err != nil {
		t.Fatal(err)
	}
	if len(agent.events) != 1 || agent.events[0].OperationID != "actions:12:1" {
		t.Fatalf("unexpected workflow history: %+v", agent.events)
	}
}

func TestWorkflowHistoryClassifiesGenericAdvisoriesAndBlockingFailures(t *testing.T) {
	client := &http.Client{Transport: actionRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/actions/workflows/custom-release.yml/runs":
			body = `{"workflow_runs":[{"id":1,"run_attempt":1,"head_branch":"v0.2.26-c.1.0","event":"push","status":"completed","conclusion":"failure","created_at":"2026-11-28T00:00:00Z"}]}`
		case "/actions/runs/1/attempts/1/jobs":
			body = `{"jobs":[{"id":11,"name":"package","status":"completed","conclusion":"failure","steps":[
			{"number":1,"name":"Advisory: cache_write","status":"completed","conclusion":"success"},
			{"number":2,"name":"Build the release image","status":"completed","conclusion":"failure"}]},
			{"id":12,"name":"other-check","status":"completed","conclusion":"success","steps":[
			{"number":1,"name":"Optional external check","status":"completed","conclusion":"failure"}]}]}`
		case "/actions/workflows/backend-ci.yml/runs":
			body = `{"workflow_runs":[{"id":2,"run_attempt":1,"head_branch":"main","status":"completed","conclusion":"failure","created_at":"2026-11-28T00:00:00Z"}]}`
		case "/actions/runs/2/attempts/1/jobs":
			body = `{"jobs":[]}`
		case "/actions/workflows/check-upstream-release.yml/runs":
			body = `{"workflow_runs":[]}`
		default:
			t.Errorf("unexpected API path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	discovery := releaseDiscovery{client: client, base: "https://api.github.com"}
	agent, _, _ := testAgent(t)
	if err := discovery.workflowHistory(context.Background(), "example/linkapi-backend", time.Time{}, agent.recordEvents); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"advisory_cache_write": "warning", "image_build": "failed", "job_2_step_1": "warning", "branch_ci": "warning"}
	for _, event := range agent.events {
		if expected, ok := want[event.Stage]; ok && expected == event.Status {
			delete(want, event.Stage)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing expected workflow records: %v", want)
	}
	if blocking := agent.blockingEvent("0.2.25-custom.5", nil, nil); blocking == nil || blocking.Version != "0.2.26-c.1.0" {
		t.Fatalf("expected only the formal release to block: %+v", blocking)
	}
}

func TestUpstreamWorkflowFailureBlocksWithoutTagUntilSuccessfulCheck(t *testing.T) {
	client := &http.Client{Transport: actionRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := `{"workflow_runs":[]}`
		switch req.URL.Path {
		case "/actions/workflows/check-upstream-release.yml/runs":
			body = `{"workflow_runs":[
				{"id":5,"run_attempt":1,"head_branch":"main","event":"schedule","status":"in_progress","created_at":"2026-11-29T00:00:00Z"},
				{"id":4,"run_attempt":1,"head_branch":"experimental","event":"workflow_dispatch","status":"completed","conclusion":"success","created_at":"2026-11-28T01:00:00Z"},
				{"id":3,"run_attempt":1,"head_branch":"main","event":"schedule","status":"completed","conclusion":"failure","created_at":"2026-11-28T00:00:00Z"}]}`
		case "/actions/runs/3/attempts/1/jobs":
			body = `{"jobs":[{"id":31,"name":"check","status":"completed","conclusion":"failure","steps":[
				{"number":1,"name":"Prepare official release merge and annotated milestone","status":"completed","conclusion":"success"},
				{"number":2,"name":"Push the merge and milestone atomically","status":"completed","conclusion":"failure"}]}]}`
		case "/actions/runs/5/attempts/1/jobs":
			body = `{"jobs":[]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	discovery := releaseDiscovery{client: client, base: "https://api.github.com"}
	agent, _, offered := testAgent(t)
	if err := discovery.workflowHistory(context.Background(), "example/linkapi-backend", time.Time{}, agent.recordEvents); err != nil {
		t.Fatal(err)
	}
	blocking := agent.blockingEvent("0.2.25-custom.5", &offered, nil)
	if blocking == nil || blocking.Source != "upstream" || blocking.Stage != "upstream_push" || blocking.Version != "" ||
		blocking.URL != "https://github.com/example/linkapi-backend/actions/runs/3/attempts/1" {
		t.Fatalf("expected the failed push with no version and a run link: %+v", blocking)
	}
	agent.recordEvents(Event{ID: "successful-check", Source: "upstream", Stage: "upstream_sync", Status: "succeeded",
		OperationID: "successful-check", OccurredAt: time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)})
	if blocking := agent.blockingEvent("0.2.25-custom.5", &offered, nil); blocking != nil {
		t.Fatalf("expected a later successful check to clear the failure: %+v", blocking)
	}
}
