package composeupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

type UpstreamCheck struct {
	Version      string    `json:"version"`
	Result       string    `json:"result"`
	CustomCommit string    `json:"custom_commit,omitempty"`
	CheckedAt    time.Time `json:"checked_at"`
}

const productionBranch = "main"

func (a *Agent) upstreamCheck(current string, offered *Release, now time.Time) *UpstreamCheck {
	report := a.readUpstream(now)
	a.discoveryMu.Lock()
	official, checked := a.officialVersion, a.discoveryAt
	a.discoveryMu.Unlock()
	if official != "" && (report == nil || newerVersion(strings.TrimPrefix(official, "v"), strings.TrimPrefix(report.Version, "v")) ||
		(report.Version == official && report.Result == "included")) {
		report = &UpstreamCheck{Version: official, Result: "available", CheckedAt: checked.UTC()}
	}
	if report == nil || report.Result == "included" {
		return nil
	}
	baseline := strings.TrimPrefix(report.Version, "v")
	if !newerVersion(baseline, current) || (offered != nil && !newerVersion(baseline, offered.Version)) {
		return nil
	}
	return report
}

func (d releaseDiscovery) latestOfficialRelease(ctx context.Context) (string, error) {
	var release githubMilestone
	_, err := d.get(ctx, "/releases/latest", "application/vnd.github+json", func(body io.Reader) error {
		return json.NewDecoder(io.LimitReader(body, 2<<20)).Decode(&release)
	})
	if err != nil {
		return "", err
	}
	if release.Draft || release.Prerelease || !officialVersionTag(release.Tag) {
		return "", errors.New("invalid official release tag")
	}
	return release.Tag, nil
}

func officialVersionTag(tag string) bool {
	baseline, ok := strings.CutPrefix(tag, "v")
	parts := versionPattern.FindStringSubmatch(baseline)
	return ok && parts != nil && parts[4] == "" && parts[5] == ""
}

func (a *Agent) dispatchUpstream(w http.ResponseWriter, r *http.Request) {
	if a.discovery == nil || a.discovery.token == "" {
		writeError(w, http.StatusServiceUnavailable, "UPSTREAM_DISPATCH_DISABLED")
		return
	}
	a.dispatchMu.Lock()
	if time.Now().Before(a.dispatchAfter) {
		a.dispatchMu.Unlock()
		writeError(w, http.StatusTooManyRequests, "UPSTREAM_DISPATCH_THROTTLED")
		return
	}
	a.dispatchAfter = time.Now().Add(time.Minute)
	a.dispatchMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	endpoint := a.discovery.base + "/actions/workflows/check-upstream-release.yml/dispatches"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(`{"ref":"`+productionBranch+`"}`))
	if err != nil {
		writeError(w, http.StatusBadGateway, "UPSTREAM_DISPATCH_FAILED")
		return
	}
	req.Header.Set("Authorization", "Bearer "+a.discovery.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	client := *a.discovery.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, "UPSTREAM_DISPATCH_FAILED")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, "UPSTREAM_DISPATCH_FAILED")
		return
	}
	writeJSON(w, http.StatusAccepted, struct{}{})
}

func (a *Agent) readUpstream(now time.Time) *UpstreamCheck {
	if a.cfg.UpstreamCheckPath == "" {
		return nil
	}
	file, err := os.Open(a.cfg.UpstreamCheckPath)
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()

	var report UpstreamCheck
	if err := DecodeJSON(file, &report); err != nil ||
		report.CheckedAt.Before(now.Add(-48*time.Hour)) || report.CheckedAt.After(now.Add(time.Minute)) ||
		!commitPattern.MatchString(report.CustomCommit) {
		return nil
	}
	switch report.Result {
	case "clean", "conflict", "included":
	default:
		return nil
	}
	if !officialVersionTag(report.Version) {
		return nil
	}
	return &report
}

func (a *Agent) recordUpstream() {
	report := a.readUpstream(time.Now())
	if report == nil {
		return
	}
	status, message := "succeeded", "Official tag merges cleanly into the custom branch."
	switch report.Result {
	case "conflict":
		status, message = "failed", "The official tag has merge conflicts with the custom branch."
	case "included":
		status, message = "skipped", "The official tag is already included in the custom branch."
	}
	id := fmt.Sprintf("upstream:%x", sha256.Sum256([]byte(report.Version+report.CustomCommit+report.CheckedAt.Format(time.RFC3339Nano))))
	a.recordEvents(Event{ID: id, Source: "upstream", Version: report.Version, OperationID: id,
		Stage: "merge_preflight", Status: status, Message: message, OccurredAt: report.CheckedAt})
}
