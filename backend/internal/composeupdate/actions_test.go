package composeupdate

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type actionRoundTrip func(*http.Request) (*http.Response, error)

func (request actionRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return request(req)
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
			body = `{"workflow_runs":[{"id":2,"run_attempt":1,"head_branch":"custom","status":"completed","conclusion":"failure","created_at":"2026-11-28T00:00:00Z"}]}`
		case "/actions/runs/2/attempts/1/jobs":
			body = `{"jobs":[]}`
		default:
			t.Errorf("unexpected API path %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	discovery := releaseDiscovery{client: client, base: "https://api.github.com"}
	agent, _, _ := testAgent(t)
	if err := discovery.workflowHistory(context.Background(), "example/linkapi-backend", agent.recordEvents); err != nil {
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
