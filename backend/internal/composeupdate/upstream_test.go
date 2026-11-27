package composeupdate

import (
	"encoding/json"
	"net/http"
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
