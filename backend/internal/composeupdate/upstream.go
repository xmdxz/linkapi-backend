package composeupdate

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"time"
)

type UpstreamCheck struct {
	Version      string    `json:"version"`
	Result       string    `json:"result"`
	CustomCommit string    `json:"custom_commit"`
	CheckedAt    time.Time `json:"checked_at"`
}

func (a *Agent) upstreamCheck(current string, offered *Release, now time.Time) *UpstreamCheck {
	report := a.readUpstream(now)
	if report == nil || report.Result == "included" {
		return nil
	}
	baseline := strings.TrimPrefix(report.Version, "v")
	if !newerVersion(baseline, current) || (offered != nil && !newerVersion(baseline, offered.Version)) {
		return nil
	}
	return report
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
	baseline, ok := strings.CutPrefix(report.Version, "v")
	parts := versionPattern.FindStringSubmatch(baseline)
	if !ok || parts == nil || parts[4] != "" || parts[5] != "" {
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
