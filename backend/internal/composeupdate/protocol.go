// Package composeupdate defines the host updater's release and Unix socket API.
package composeupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxJSON = 64 * 1024

const versionNumber = `(0|[1-9][0-9]{0,8})`

var (
	versionPattern     = regexp.MustCompile(`^` + versionNumber + `\.` + versionNumber + `\.` + versionNumber + `(?:-custom\.([1-9][0-9]{0,8})|-c\.` + versionNumber + `\.` + versionNumber + `)?$`)
	imageRepoPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*/[a-z0-9]+(?:[._/-][a-z0-9]+)*$`)
	shaPattern         = regexp.MustCompile(`^[a-f0-9]{64}$`)
	commitPattern      = regexp.MustCompile(`^[a-f0-9]{40}$`)
	operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)
	projectNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	containerIDPattern = regexp.MustCompile(`^[a-f0-9]{12,64}$`)
)

const (
	LabelVersion  = "org.opencontainers.image.version"
	LabelCommit   = "org.opencontainers.image.revision"
	LabelBaseline = "org.linkapi.upstream.version"
)

type Release struct {
	Version      string    `json:"version"`
	Baseline     string    `json:"upstream_version"`
	Commit       string    `json:"commit"`
	Image        string    `json:"image"`
	PublishedAt  time.Time `json:"published_at"`
	Notes        string    `json:"notes,omitempty"`
	RollbackFrom string    `json:"rollback_from,omitempty"`
}

func (r Release) Validate(repository string) error {
	parts := versionPattern.FindStringSubmatch(r.Version)
	if len(parts) == 0 || (parts[4] == "" && parts[5] == "") || r.Baseline != "v"+strings.Join(parts[1:4], ".") {
		return errors.New("release version must be BASE-c.M.N or legacy BASE-custom.N with a matching upstream version")
	}
	image, digest, ok := strings.Cut(r.Image, "@sha256:")
	if !ok || image != repository || !imageRepoPattern.MatchString(repository) || !shaPattern.MatchString(digest) {
		return errors.New("release image must pin a digest in the configured image repository")
	}
	if !commitPattern.MatchString(r.Commit) || r.PublishedAt.IsZero() {
		return errors.New("release requires a full Git commit and publication time")
	}
	if len(r.Notes) > 8192 || (parts[5] != "" && strings.TrimSpace(r.Notes) == "") {
		return errors.New("milestone releases require notes of at most 8192 bytes")
	}
	if r.RollbackFrom != "" && !newerVersion(r.Version, r.RollbackFrom) {
		return errors.New("rollback_from must name an older version")
	}
	return nil
}

func (r Release) Target() string {
	data, _ := json.Marshal(r)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r Release) MilestoneURL() string {
	image, _, pinned := strings.Cut(r.Image, "@sha256:")
	repository, ghcr := strings.CutPrefix(image, "ghcr.io/")
	if !pinned || !ghcr || !githubRepositoryPattern.MatchString(repository) || !milestoneVersion(r.Version) {
		return ""
	}
	return "https://github.com/" + repository + "/releases/tag/v" + r.Version
}

func newerVersion(candidate, current string) bool {
	left, right := versionPattern.FindStringSubmatch(candidate), versionPattern.FindStringSubmatch(current)
	if left == nil || right == nil {
		return false
	}
	for _, index := range []int{1, 2, 3} {
		leftNumber, _ := strconv.Atoi(left[index])
		rightNumber, _ := strconv.Atoi(right[index])
		if leftNumber != rightNumber {
			return leftNumber > rightNumber
		}
	}
	if (left[5] != "") != (right[5] != "") {
		return left[5] != ""
	}
	for _, index := range []int{4, 5, 6} {
		leftNumber, _ := strconv.Atoi(left[index])
		rightNumber, _ := strconv.Atoi(right[index])
		if leftNumber != rightNumber {
			return leftNumber > rightNumber
		}
	}
	return false
}

func milestoneVersion(version string) bool {
	parts := versionPattern.FindStringSubmatch(version)
	return parts != nil && parts[5] != ""
}

type StartRequest struct {
	OperationID string `json:"operation_id"`
	Current     string `json:"current_version,omitempty"`
	Target      string `json:"target"`
}

func (r StartRequest) Valid() bool {
	return operationIDPattern.MatchString(r.OperationID) && shaPattern.MatchString(r.Target)
}

type Operation struct {
	ID        string    `json:"id"`
	Version   string    `json:"version"`
	Phase     string    `json:"phase"`
	Message   string    `json:"message,omitempty"`
	StartedAt time.Time `json:"started_at"`
}

func (o Operation) Active() bool {
	switch o.Phase {
	case "queued", "pulling", "switching", "rolling_back":
		return true
	default:
		return false
	}
}

type Check struct {
	Blocking         *Event         `json:"blocking,omitempty"`
	Release          *Release       `json:"release,omitempty"`
	Operation        *Operation     `json:"operation,omitempty"`
	Warning          string         `json:"warning,omitempty"`
	Upstream         *UpstreamCheck `json:"upstream,omitempty"`
	CustomReleaseURL string         `json:"custom_release_url,omitempty"`
}

func DecodeJSON(r io.Reader, out any) error {
	limited := &io.LimitedReader{R: r, N: maxJSON + 1}
	decoder := json.NewDecoder(limited)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF || limited.N == 0 {
		return fmt.Errorf("expected a single JSON document of at most %d bytes", maxJSON)
	}
	return nil
}
