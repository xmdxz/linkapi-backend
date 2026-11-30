package composeupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeDeployment struct {
	previous  installedImage
	pulled    int
	switched  []string
	pullErr   error
	targetErr error
}

func (d *fakeDeployment) Running(context.Context) (installedImage, error) { return d.previous, nil }
func (d *fakeDeployment) PinPrevious(context.Context, string) (string, error) {
	return "linkapi-backend-rollback:previous", nil
}
func (d *fakeDeployment) Pull(context.Context, Release) (string, error) {
	d.pulled++
	return "sha256:" + strings.Repeat("c", 64), d.pullErr
}
func (d *fakeDeployment) Switch(_ context.Context, ref string, _ installedImage) error {
	d.switched = append(d.switched, ref)
	if len(d.switched) == 1 {
		return d.targetErr
	}
	return nil
}

func testAgent(t *testing.T) (*Agent, *fakeDeployment, Release) {
	t.Helper()
	dir := t.TempDir()
	cfg := HostConfig{
		SocketPath: filepath.Join(dir, "updater.sock"), StateDir: dir,
		ManifestPath: filepath.Join(dir, "release.json"), ImageRepository: "ghcr.io/example/linkapi-backend",
		ProjectDir: dir, ProjectName: "linkapi-test", ComposeFiles: []string{filepath.Join(dir, "compose.yml")},
		HealthPort: 8080,
	}
	docker := &fakeDeployment{previous: installedImage{ID: "sha256:" + strings.Repeat("a", 64), Version: "0.1.176-custom.1"}}
	release := Release{
		Version: "0.1.176-custom.2", Baseline: "v0.1.176", Commit: strings.Repeat("b", 40),
		Image: cfg.ImageRepository + "@sha256:" + strings.Repeat("d", 64), PublishedAt: time.Now().UTC(),
	}
	agent, err := newAgent(cfg, docker)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomicJSON(cfg.ManifestPath, release); err != nil {
		t.Fatal(err)
	}
	return agent, docker, release
}

func request(t *testing.T, a *Agent, method, path string, data any, want int) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	a.Handler().ServeHTTP(res, httptest.NewRequest(method, path, bytes.NewReader(body)))
	if res.Code != want {
		t.Fatalf("%s %s returned %d, want %d (%s)", method, path, res.Code, want, res.Body)
	}
	return res
}

func TestHostConfigComposeServiceName(t *testing.T) {
	agent, _, _ := testAgent(t)
	config := agent.cfg
	if config.serviceName() != "sub2api" {
		t.Fatal("existing installations must retain the original Compose service name")
	}
	config.ServiceName = "linkapi"
	if err := config.Validate(); err != nil || config.serviceName() != "linkapi" {
		t.Fatalf("invalid production Compose service: %v", err)
	}
	config.ServiceName = "--all"
	if config.Validate() == nil {
		t.Fatal("invalid Compose service name was accepted")
	}
}

func TestCheckIncludesCustomReleaseLinkWithoutUpdate(t *testing.T) {
	agent, _, release := testAgent(t)
	agent.cfg.ReleaseSource = "example/linkapi-backend"
	release.Version = "0.1.176-c.1.2"
	release.Notes = "Milestone notes"
	if err := writeAtomicJSON(agent.cfg.ManifestPath, release); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		query string
		link  string
	}{
		{"version=" + release.Version, ""},
		{"release_links=true&version=" + release.Version, "https://github.com/example/linkapi-backend/releases/tag/v0.1.176-c.1.2"},
		{"release_links=true&version=0.1.177-custom.1", "https://github.com/example/linkapi-backend/releases"},
	} {
		res := request(t, agent, http.MethodGet, "/check?status_schema=3&"+scenario.query, nil, http.StatusOK)
		var result Check
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || result.Release != nil || result.CustomReleaseURL != scenario.link {
			t.Fatalf("unexpected response for %s: %s", scenario.query, res.Body)
		}
	}
}

func TestAgentValidatesReviewedTargetAndResumes(t *testing.T) {
	a, docker, release := testAgent(t)
	res := request(t, a, http.MethodGet, "/check?version="+docker.previous.Version, nil, http.StatusOK)
	var check Check
	if err := json.Unmarshal(res.Body.Bytes(), &check); err != nil || check.Release == nil || check.Release.Target() != release.Target() {
		t.Fatalf("invalid release response: %s", res.Body)
	}

	input := StartRequest{OperationID: "first", Current: docker.previous.Version, Target: release.Target()}
	stale := input
	stale.Target = strings.Repeat("0", 64)
	request(t, a, http.MethodPost, "/update", stale, http.StatusConflict)
	request(t, a, http.MethodPost, "/update", input, http.StatusAccepted)
	duplicate := input
	duplicate.Current = release.Version
	request(t, a, http.MethodPost, "/update", duplicate, http.StatusAccepted)
	concurrent := input
	concurrent.OperationID = "other"
	request(t, a, http.MethodPost, "/update", concurrent, http.StatusConflict)
	if docker.pulled != 0 || len(docker.switched) != 0 {
		t.Fatal("Docker should only run after the update is journaled")
	}

	restarted, err := newAgent(a.cfg, docker)
	if err != nil {
		t.Fatal(err)
	}
	restarted.runPending(context.Background())
	request(t, restarted, http.MethodPost, "/update", duplicate, http.StatusAccepted)
	res = request(t, restarted, http.MethodGet, "/operations/first", nil, http.StatusOK)
	var op Operation
	if err := json.Unmarshal(res.Body.Bytes(), &op); err != nil || op.Phase != "succeeded" || op.Version != release.Version {
		t.Fatalf("invalid operation response: %s", res.Body)
	}
	if docker.pulled != 1 || len(docker.switched) != 1 || docker.switched[0] != release.Image {
		t.Fatalf("unexpected deployment: pulls=%d switches=%v", docker.pulled, docker.switched)
	}
	historyAgent, err := newAgent(a.cfg, docker)
	if err != nil {
		t.Fatal(err)
	}
	res = request(t, historyAgent, http.MethodGet, "/events", nil, http.StatusOK)
	var events []Event
	if err := json.Unmarshal(res.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	stages := make(map[string]int)
	for _, event := range events {
		if event.OperationID == "first" && event.Status == "succeeded" {
			stages[event.Stage]++
		}
	}
	for _, stage := range []string{"approval", "preflight", "retain_previous", "pull", "revalidate", "switch", "health"} {
		if stages[stage] != 1 {
			t.Errorf("expected one successful %s event after restart, got %d", stage, stages[stage])
		}
	}
}

func TestAgentOnlyRollsBackWithExplicitCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name       string
		compatible bool
		pullErr    error
		wantPhase  string
		switches   int
	}{
		{name: "image failed verification", pullErr: errors.New("pull failed"), wantPhase: "failed"},
		{name: "no rollback approval", wantPhase: "failed", switches: 1},
		{name: "approved previous version", compatible: true, wantPhase: "rolled_back", switches: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, docker, release := testAgent(t)
			docker.pullErr = tc.pullErr
			docker.targetErr = errors.New("verify running version failed")
			if tc.compatible {
				release.RollbackFrom = docker.previous.Version
				if err := writeAtomicJSON(a.cfg.ManifestPath, release); err != nil {
					t.Fatal(err)
				}
			}
			request(t, a, http.MethodPost, "/update",
				StartRequest{OperationID: "first", Current: docker.previous.Version, Target: release.Target()}, http.StatusAccepted)
			a.runPending(context.Background())
			if a.state.Phase != tc.wantPhase || len(docker.switched) != tc.switches {
				t.Fatalf("got phase %s with switches %v", a.state.Phase, docker.switched)
			}
		})
	}
}

func TestAgentStopsWhenReleaseIsWithdrawn(t *testing.T) {
	a, docker, release := testAgent(t)
	request(t, a, http.MethodPost, "/update",
		StartRequest{OperationID: "first", Current: docker.previous.Version, Target: release.Target()}, http.StatusAccepted)
	release.Image = a.cfg.ImageRepository + "@sha256:" + strings.Repeat("e", 64)
	if err := writeAtomicJSON(a.cfg.ManifestPath, release); err != nil {
		t.Fatal(err)
	}
	a.runPending(context.Background())
	if a.state.Phase != "failed" || docker.pulled != 0 || len(docker.switched) != 0 {
		t.Fatalf("withdrawn release was used: %#v", a.state)
	}
}

func TestManifestRequiresPinnedPrivateRelease(t *testing.T) {
	a, _, release := testAgent(t)
	invalid := release
	invalid.Image = a.cfg.ImageRepository + ":latest"
	if invalid.Validate(a.cfg.ImageRepository) == nil {
		t.Fatal("accepted mutable image tag")
	}
	if release.Validate("ghcr.io/other/linkapi-backend") == nil {
		t.Fatal("accepted an image outside the configured repository")
	}
	if !newerVersion("0.1.176-custom.10", "0.1.176-custom.2") ||
		!newerVersion("0.1.177-custom.1", "0.1.176-custom.10") || newerVersion("0.1.176-custom.1", "0.1.177") {
		t.Fatal("custom versions must sort by official baseline then numeric revision")
	}
}

func TestMilestoneVersionOrdering(t *testing.T) {
	for _, versions := range [][2]string{
		{"0.2.26-c.1.0", "0.2.26-custom.100601"},
		{"0.2.26-c.1.10", "0.2.26-c.1.9"},
		{"0.2.26-c.2.0", "0.2.26-c.1.999"},
		{"0.2.27-c.1.0", "0.2.26-c.2.0"},
	} {
		if !newerVersion(versions[0], versions[1]) || newerVersion(versions[1], versions[0]) ||
			newerVersion(versions[0], versions[0]) {
			t.Errorf("incorrect ordering for %q and %q", versions[0], versions[1])
		}
	}
}

func TestChangingReleaseRepositoryRequiresNoActiveUpdate(t *testing.T) {
	agent, docker, release := testAgent(t)
	request(t, agent, http.MethodPost, "/update",
		StartRequest{OperationID: "prior", Current: docker.previous.Version, Target: release.Target()}, http.StatusAccepted)
	config := agent.cfg
	config.ImageRepository = "ghcr.io/example/new-channel"
	config.ReleaseSource = "example/new-channel"
	if _, err := newAgent(config, docker); err == nil {
		t.Fatal("changed repository with an active update")
	}
	agent.runPending(context.Background())
	restarted, err := newAgent(config, docker)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.state == nil || restarted.state.Phase != "succeeded" {
		t.Fatal("expected to retain the completed update history")
	}
}
