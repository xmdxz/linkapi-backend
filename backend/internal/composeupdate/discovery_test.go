package composeupdate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDiscoverMilestoneWithoutInstalling(t *testing.T) {
	agent, docker, release := testAgent(t)
	agent.cfg.ReleaseSource = "example/linkapi-backend"
	docker.previous.Version = "0.2.26-custom.100601"
	release.Version, release.Baseline, release.Notes = "0.2.26-c.1.10", "v0.2.26", "Milestone notes"
	var withdrawn, networkFailure bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected discovery request: %s %s", r.Method, r.URL)
		}
		if networkFailure {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/releases":
			if withdrawn {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			if r.URL.Query().Get("page") == "1" {
				w.Header().Set("Link", `<https://api.github.com/ignored>; rel="next"`)
				_, _ = w.Write([]byte(`[
					{"tag_name":"v0.2.27-c.1.1","draft":true,"assets":[{"id":7,"name":"release.arm64.json"}]},
					{"tag_name":"v0.2.28-c.1.1","prerelease":true,"assets":[{"id":8,"name":"release.arm64.json"}]},
					{"tag_name":"v0.2.29-c.1.1","assets":[]},
					{"tag_name":"v0.2.26-c.1.9","assets":[{"id":9,"name":"release.arm64.json"}]}
				]`))
				return
			}
			_, _ = w.Write([]byte(`[{"tag_name":"v0.2.26-c.1.10","assets":[{"id":10,"name":"release.arm64.json"}]}]`))
		case "/releases/assets/10":
			if r.Header.Get("Accept") != "application/octet-stream" {
				t.Error("asset request must ask for the manifest, not asset metadata")
			}
			_ = json.NewEncoder(w).Encode(release)
		default:
			t.Errorf("unexpected discovery path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	discovery := releaseDiscovery{client: server.Client(), base: server.URL, token: "test-token"}
	refresh := func() error { return discovery.refresh(context.Background(), agent.cfg) }
	check := func() Check {
		t.Helper()
		var result Check
		res := request(t, agent, http.MethodGet, "/check?version="+docker.previous.Version, nil, http.StatusOK)
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	validImage := release.Image
	release.Image = "ghcr.io/other/linkapi-backend@sha256:" + strings.Repeat("d", 64)
	if err := refresh(); err == nil || check().Release != nil {
		t.Fatal("an image outside the configured repository was discovered")
	}
	release.Image = validImage
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	result := check()
	if result.Release == nil || result.Release.Version != release.Version || result.Operation != nil || docker.pulled != 0 || len(docker.switched) != 0 {
		t.Fatalf("discovery must offer the milestone without switching: %+v", result)
	}
	if result.Release.MilestoneURL() != "https://github.com/example/linkapi-backend/releases/tag/v0.2.26-c.1.10" {
		t.Fatal("missing milestone release link")
	}
	networkFailure = true
	if err := refresh(); err == nil || check().Release == nil {
		t.Fatal("temporary GitHub failures must keep the last discovered release")
	}
	networkFailure, withdrawn = false, true
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(agent.cfg.ManifestPath); !os.IsNotExist(err) || check().Release != nil {
		t.Fatal("an unpublished milestone must no longer be offered")
	}
}

func TestCheckRefreshesDiscoveryWithCacheAndForce(t *testing.T) {
	agent, docker, release := testAgent(t)
	agent.cfg.ReleaseSource = "example/linkapi-backend"
	release.Version, release.Baseline, release.Notes = "0.2.26-c.1.0", "v0.2.26", "Milestone notes"
	var calls atomic.Int32
	var officialCalls atomic.Int32
	var unavailable atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			officialCalls.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("the public upstream check must not send private credentials")
			}
			_, _ = w.Write([]byte(`{"tag_name":"v0.2.27"}`))
		case "/releases":
			calls.Add(1)
			if unavailable.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`[{"tag_name":"v0.2.26-c.1.0","assets":[{"id":1,"name":"release.arm64.json"}]}]`))
		case "/releases/assets/1":
			_ = json.NewEncoder(w).Encode(release)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	agent.discovery = &releaseDiscovery{client: server.Client(), base: server.URL}
	agent.officialDiscovery = &releaseDiscovery{client: server.Client(), base: server.URL}
	check := func(force bool) Check {
		t.Helper()
		path := "/check?status_schema=3&version=0.2.25"
		if force {
			path += "&force=true"
		}
		var result Check
		res := request(t, agent, http.MethodGet, path, nil, http.StatusOK)
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Release == nil || result.Release.Version != release.Version {
			t.Fatalf("expected last known release: %+v", result)
		}
		if result.Upstream == nil || result.Upstream.Result != "available" || result.Upstream.Version != "v0.2.27" || result.Blocking != nil {
			t.Fatalf("expected the separate upstream notice: %+v", result)
		}
		return result
	}
	check(false)
	check(false)
	if calls.Load() != 1 {
		t.Fatalf("ordinary checks should share the discovery cache: %d calls", calls.Load())
	}
	agent.discoveryAt = time.Now().Add(-discoveryCacheTTL)
	check(false)
	unavailable.Store(true)
	if result := check(true); result.Warning == "" || calls.Load() != 3 {
		t.Fatalf("forced check must bypass the cache and report fallback: %+v, %d calls", result, calls.Load())
	}
	if result := check(false); result.Warning == "" || calls.Load() != 3 || officialCalls.Load() != 3 {
		t.Fatalf("a cached failure should retain the warning without retrying: %+v, %d calls", result, calls.Load())
	}
	if docker.pulled != 0 || len(docker.switched) != 0 {
		t.Fatal("checking updates must not install anything")
	}
}
