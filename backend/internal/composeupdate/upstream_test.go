package composeupdate

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckShowsOnlyUnresolvedNewerUpstream(t *testing.T) {
	a, docker, release := testAgent(t)
	a.cfg.UpstreamCheckPath = filepath.Join(a.cfg.StateDir, "upstream.json")
	report := UpstreamCheck{
		Version: "v0.2.25", Result: "conflict", CustomCommit: strings.Repeat("b", 40),
		CheckedAt: time.Now().UTC(),
	}
	save := func() {
		t.Helper()
		if err := writeAtomicJSON(a.cfg.UpstreamCheckPath, report); err != nil {
			t.Fatal(err)
		}
	}
	check := func(version string, modern bool) Check {
		t.Helper()
		path := "/check?version=" + version
		if modern {
			path += "&status_schema=2"
		}
		res := request(t, a, http.MethodGet, path, nil, http.StatusOK)
		var result Check
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	save()
	result := check(docker.previous.Version, true)
	if result.Upstream == nil || result.Upstream.Result != "conflict" || result.Release == nil {
		t.Fatalf("an existing safe release and the conflict must both be visible: %+v", result)
	}
	if result := check(docker.previous.Version, false); result.Upstream != nil || result.Release == nil {
		t.Fatalf("older update clients must still see the release: %+v", result)
	}
	if result := check("0.2.25-custom.4", true); result.Upstream != nil {
		t.Fatalf("running the same official baseline should clear the conflict: %+v", result)
	}
	release.Baseline, release.Version = "v0.2.25", "0.2.25-custom.1"
	if err := writeAtomicJSON(a.cfg.ManifestPath, release); err != nil {
		t.Fatal(err)
	}
	if result := check(docker.previous.Version, true); result.Upstream != nil || result.Release == nil {
		t.Fatalf("an approved image resolves the warning for its baseline: %+v", result)
	}
	report.Version = "v0.2.26"
	report.CheckedAt = time.Now().Add(-49 * time.Hour)
	save()
	if result := check(docker.previous.Version, true); result.Upstream != nil {
		t.Fatalf("stale reports must not turn the page red: %+v", result)
	}
}

func TestDispatchUpstreamUsesFixedWorkflowAndThrottles(t *testing.T) {
	agent, docker, _ := testAgent(t)
	request(t, agent, http.MethodPost, "/upstream-sync", nil, http.StatusServiceUnavailable)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/actions/workflows/check-upstream-release.yml/dispatches" ||
			r.Header.Get("Authorization") != "Bearer test-release-token" || string(body) != `{"ref":"custom"}` {
			t.Error("unexpected workflow dispatch request")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	agent.discovery = &releaseDiscovery{client: server.Client(), base: server.URL, token: "test-release-token"}
	request(t, agent, http.MethodPost, "/upstream-sync", nil, http.StatusAccepted)
	request(t, agent, http.MethodPost, "/upstream-sync", nil, http.StatusTooManyRequests)
	if docker.pulled != 0 || len(docker.switched) != 0 {
		t.Fatal("dispatch must not install an update")
	}
}
