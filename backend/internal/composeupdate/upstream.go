package composeupdate

import (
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
	if a.cfg.UpstreamCheckPath == "" {
		return nil
	}
	file, err := os.Open(a.cfg.UpstreamCheckPath)
	if err != nil {
		return nil
	}
	defer file.Close()

	var report UpstreamCheck
	if err := DecodeJSON(file, &report); err != nil ||
		report.CheckedAt.Before(now.Add(-48*time.Hour)) || report.CheckedAt.After(now.Add(time.Minute)) ||
		!commitPattern.MatchString(report.CustomCommit) {
		return nil
	}
	switch report.Result {
	case "clean", "conflict":
	default:
		return nil
	}
	baseline, ok := strings.CutPrefix(report.Version, "v")
	parts := versionPattern.FindStringSubmatch(baseline)
	if !ok || parts == nil || parts[4] != "" || parts[5] != "" || !newerVersion(baseline, current) {
		return nil
	}
	if offered != nil && !newerVersion(baseline, offered.Version) {
		return nil
	}
	return &report
}
