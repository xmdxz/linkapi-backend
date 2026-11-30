package composeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// HostConfig is loaded on the host. Its state and release files must be
// writable only by the operators of this Compose deployment.
type HostConfig struct {
	SocketPath        string    `json:"socket_path"`
	SocketGID         int       `json:"socket_gid"`
	StateDir          string    `json:"state_dir"`
	ManifestPath      string    `json:"manifest_path"`
	ReleaseSource     string    `json:"release_source,omitempty"`
	ActionsSince      time.Time `json:"actions_since,omitempty"`
	UpstreamCheckPath string    `json:"upstream_check_path,omitempty"`
	ImageRepository   string    `json:"image_repository"`
	ProjectDir        string    `json:"project_dir"`
	ProjectName       string    `json:"project_name"`
	ServiceName       string    `json:"service_name,omitempty"`
	ComposeFiles      []string  `json:"compose_files"`
	EnvFile           string    `json:"env_file,omitempty"`
	HealthPort        int       `json:"health_port"`
}

func (c HostConfig) Validate() error {
	if !imageRepoPattern.MatchString(c.ImageRepository) || !projectNamePattern.MatchString(c.ProjectName) ||
		!projectNamePattern.MatchString(c.serviceName()) || len(c.ComposeFiles) == 0 || c.HealthPort < 1 || c.HealthPort > 65535 || c.SocketGID < 0 {
		return errors.New("configure the image repository, Compose project, socket group and health port")
	}
	paths := []string{c.SocketPath, c.StateDir, c.ManifestPath, c.ProjectDir}
	paths = append(paths, c.ComposeFiles...)
	if c.EnvFile != "" {
		paths = append(paths, c.EnvFile)
	}
	if c.UpstreamCheckPath != "" {
		paths = append(paths, c.UpstreamCheckPath)
	}
	if c.ReleaseSource != "" && (!githubRepositoryPattern.MatchString(c.ReleaseSource) ||
		c.ImageRepository != "ghcr.io/"+strings.ToLower(c.ReleaseSource)) {
		return errors.New("release_source requires the matching GitHub Container Registry image repository")
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return errors.New("updater paths must be absolute")
		}
	}
	return nil
}

func (c HostConfig) imageOverride() string { return filepath.Join(c.StateDir, "image.override.yml") }

func (c HostConfig) serviceName() string {
	if c.ServiceName == "" {
		return "sub2api"
	}
	return c.ServiceName
}

type installedImage struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

type deployment interface {
	Running(context.Context) (installedImage, error)
	PinPrevious(context.Context, string) (string, error)
	Pull(context.Context, Release) (string, error)
	Switch(context.Context, string, installedImage) error
}

type journal struct {
	Operation
	Request     StartRequest   `json:"request"`
	Release     Release        `json:"release"`
	Previous    installedImage `json:"previous"`
	PreviousRef string         `json:"previous_ref,omitempty"`
	CandidateID string         `json:"candidate_id,omitempty"`
}

type Agent struct {
	cfg               HostConfig
	docker            deployment
	discovery         *releaseDiscovery
	discoveryMu       sync.Mutex
	discoveryActive   *discoveryAttempt
	discoveryAt       time.Time
	discoveryErr      error
	officialVersion   string
	officialErr       error
	officialDiscovery *releaseDiscovery
	dispatchMu        sync.Mutex
	dispatchAfter     time.Time

	mu       sync.Mutex
	state    *journal
	wake     chan struct{}
	eventsMu sync.Mutex
	events   []Event
}

func NewAgent(cfg HostConfig) (*Agent, error) {
	return newAgent(cfg, dockerDeployment{cfg})
}

func newAgent(cfg HostConfig, docker deployment) (*Agent, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	a := &Agent{cfg: cfg, docker: docker, wake: make(chan struct{}, 1)}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return nil, err
	}
	a.loadEvents()
	file, err := os.Open(a.journalPath())
	if err == nil {
		defer func() { _ = file.Close() }()
		var saved journal
		if err := DecodeJSON(file, &saved); err != nil {
			return nil, errors.New("could not read updater operation state")
		}
		repository := cfg.ImageRepository
		if !saved.Active() {
			repository, _, _ = strings.Cut(saved.Release.Image, "@sha256:")
		}
		if err := saved.Release.Validate(repository); err != nil {
			return nil, err
		}
		if !saved.Request.Valid() || saved.Request.OperationID != saved.ID ||
			saved.Request.Target != saved.Release.Target() || saved.Release.Version != saved.Version {
			return nil, errors.New("updater operation state does not match its recorded release")
		}
		a.state = &saved
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return a, nil
}

func (a *Agent) journalPath() string { return filepath.Join(a.cfg.StateDir, "operation.json") }

func (a *Agent) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /check", a.check)
	mux.HandleFunc("POST /upstream-sync", a.dispatchUpstream)
	mux.HandleFunc("POST /update", a.start)
	mux.HandleFunc("GET /operations/{id}", a.status)
	mux.HandleFunc("GET /events", a.listEvents)
	return mux
}

func (a *Agent) readRelease() (Release, error) {
	return readManifest(a.cfg.ManifestPath, a.cfg.ImageRepository)
}

func readManifest(path, repository string) (Release, error) {
	file, err := os.Open(path)
	if err != nil {
		return Release{}, err
	}
	defer func() { _ = file.Close() }()
	var release Release
	if err := DecodeJSON(file, &release); err != nil {
		return Release{}, err
	}
	return release, release.Validate(repository)
}

func (a *Agent) check(w http.ResponseWriter, r *http.Request) {
	var result Check
	query := r.URL.Query()
	if err := a.refreshDiscoveredRelease(r.Context(), query.Get("force") == "true"); err != nil {
		result.Warning = "Could not check GitHub for a new release. Showing the last known result."
	}
	a.mu.Lock()
	if a.state != nil {
		current := a.state.Operation
		result.Operation = &current
	}
	a.mu.Unlock()

	release, err := a.readRelease()
	current := query.Get("version")
	switch {
	case a.cfg.ReleaseSource != "" && errors.Is(err, os.ErrNotExist):
	case err != nil:
		result.Warning = "The custom release manifest is unavailable or invalid."
	case newerVersion(release.Version, current):
		result.Release = &release
	}
	schema := query.Get("status_schema")
	if query.Get("release_links") == "true" && a.cfg.ReleaseSource != "" {
		result.CustomReleaseURL = "https://github.com/" + a.cfg.ReleaseSource + "/releases"
		if milestoneVersion(current) {
			result.CustomReleaseURL += "/tag/v" + current
		}
	}
	if schema == "2" || schema == "3" {
		now := time.Now()
		result.Upstream = a.upstreamCheck(current, result.Release, now)
		a.discoveryMu.Lock()
		if a.officialErr != nil && result.Warning == "" {
			result.Warning = "Could not check the latest official Sub2API release."
		}
		a.discoveryMu.Unlock()
	}
	if schema == "3" {
		result.Blocking = a.blockingEvent(current, result.Release, result.Operation)
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *Agent) start(w http.ResponseWriter, r *http.Request) {
	var input StartRequest
	if err := DecodeJSON(r.Body, &input); err != nil || !input.Valid() {
		writeError(w, http.StatusBadRequest, "INVALID_UPDATE_REQUEST")
		return
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != nil {
		if a.state.ID == input.OperationID {
			if a.state.Request.Target != input.Target {
				writeError(w, http.StatusConflict, "UPDATE_TARGET_CHANGED")
				return
			}
			writeJSON(w, http.StatusAccepted, a.state.Operation)
			return
		}
		if a.state.Active() {
			writeError(w, http.StatusConflict, "UPDATE_BUSY")
			return
		}
	}
	release, err := a.readRelease()
	if err != nil || release.Target() != input.Target || !newerVersion(release.Version, input.Current) {
		writeError(w, http.StatusConflict, "UPDATE_TARGET_CHANGED")
		return
	}
	next := journal{
		Operation: Operation{ID: input.OperationID, Version: release.Version, Phase: "queued", StartedAt: time.Now().UTC()},
		Release:   release,
		Request:   input,
	}
	if err := a.saveLocked(next); err != nil {
		writeError(w, http.StatusServiceUnavailable, "UPDATE_STATE_UNAVAILABLE")
		return
	}
	a.installEvent(next, "approval", "succeeded", "Administrator approved the pinned release for this site.")
	writeJSON(w, http.StatusAccepted, next.Operation)
	select {
	case a.wake <- struct{}{}:
	default:
	}
}

func (a *Agent) status(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == nil || a.state.ID != r.PathValue("id") {
		writeError(w, http.StatusNotFound, "UPDATE_NOT_FOUND")
		return
	}
	writeJSON(w, http.StatusOK, a.state.Operation)
}

func (a *Agent) Run(ctx context.Context) {
	// Recover a journaled update after a host or updater restart.
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.runPending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-a.wake:
		}
	}
}

func (a *Agent) runPending(ctx context.Context) {
	a.mu.Lock()
	if a.state == nil || !a.state.Active() {
		a.mu.Unlock()
		return
	}
	job := *a.state
	a.mu.Unlock()

	advance := func(phase, message string) bool {
		if ctx.Err() != nil {
			return false
		}
		job.Phase, job.Message = phase, message
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := a.saveLocked(job); err != nil {
			log.Printf("could not persist compose update phase %s", phase)
			return false
		}
		return true
	}

	if job.Phase == "queued" || job.Phase == "pulling" {
		a.installEvent(job, "preflight", "running", "Checking the approved manifest and running service.")
		// The approved manifest can be withdrawn before a switch. A job that
		// has started replacing the container always recovers its pinned target.
		if !a.isApproved(job) {
			a.installEvent(job, "preflight", "failed", "The approved release changed before the container was replaced.")
			advance("failed", "The approved release changed before the container was replaced.")
			return
		}

		preflight, cancel := context.WithTimeout(ctx, 20*time.Second)
		previous, err := a.docker.Running(preflight)
		if err != nil || previous.Version != job.Request.Current {
			cancel()
			a.installEvent(job, "preflight", "failed", "The running service did not report the expected healthy version.")
			advance("failed", "Could not confirm the version and health of the running service.")
			return
		}
		previousRef, err := a.docker.PinPrevious(preflight, previous.ID)
		cancel()
		if err != nil {
			a.installEvent(job, "retain_previous", "failed", "Could not pin the previous image for recovery.")
			advance("failed", "Could not retain the current image for recovery.")
			return
		}
		job.Previous, job.PreviousRef = previous, previousRef
		a.installEvent(job, "preflight", "succeeded", "The running version was verified.")
		a.installEvent(job, "retain_previous", "succeeded", "The previous image was pinned for recovery.")
		if !advance("pulling", "") {
			return
		}
		pullCtx, cancel := context.WithTimeout(ctx, 12*time.Minute)
		a.installEvent(job, "pull", "running", "Pulling the approved digest and checking its version, baseline and commit labels.")
		id, err := a.docker.Pull(pullCtx, job.Release)
		cancel()
		if err != nil {
			a.installEvent(job, "pull", "failed", "Docker could not pull the approved digest or its image labels did not match the manifest.")
			advance("failed", "Could not pull or verify the approved image. The running service was left in place.")
			return
		}
		a.installEvent(job, "pull", "succeeded", "The approved digest and image labels were verified.")
		if !a.isApproved(job) {
			a.installEvent(job, "revalidate", "failed", "The approved release changed during the pull.")
			advance("failed", "The approved release changed before the container was replaced.")
			return
		}
		preflight, cancel = context.WithTimeout(ctx, 20*time.Second)
		running, err := a.docker.Running(preflight)
		cancel()
		if err != nil || running != job.Previous {
			a.installEvent(job, "revalidate", "failed", "The running service changed while pulling the candidate.")
			advance("failed", "The running service changed while the release was being pulled.")
			return
		}
		a.installEvent(job, "revalidate", "succeeded", "The approved manifest and the running service were unchanged.")
		job.CandidateID = id
		if !advance("switching", "") {
			return
		}
	}

	if job.Phase == "switching" {
		a.installEvent(job, "switch", "running", "Recreating only the application container and waiting for Compose health checks.")
		switchCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		err := a.docker.Switch(switchCtx, job.Release.Image, installedImage{ID: job.CandidateID, Version: job.Version})
		cancel()
		if err == nil {
			a.installEvent(job, "switch", "succeeded", "Compose recreated the application container and reported it healthy.")
			a.installEvent(job, "health", "succeeded", "The running image ID and healthy application version match the approved release.")
			advance("succeeded", "The new container is healthy and running the approved version.")
			return
		}
		if errors.Is(err, errSwitchHealth) {
			a.installEvent(job, "switch", "succeeded", "Compose recreated the application container and reported it healthy.")
			a.installEvent(job, "health", "failed", "Independent verification did not confirm the approved image ID and healthy version.")
		} else {
			a.installEvent(job, "switch", "failed", "Compose could not recreate the application container or its readiness check failed.")
		}
		if job.Release.RollbackFrom != job.Previous.Version {
			advance("failed", "The new container failed verification. Automatic rollback is unavailable for this release.")
			return
		}
		if !advance("rolling_back", "") {
			return
		}
	}
	if job.Phase == "rolling_back" {
		a.installEvent(job, "rollback", "running", "Restoring the previously pinned application image.")
		rollbackCtx, cancel := context.WithTimeout(ctx, 4*time.Minute)
		err := a.docker.Switch(rollbackCtx, job.PreviousRef, job.Previous)
		cancel()
		if err != nil {
			a.installEvent(job, "rollback", "failed", "The previous application image did not pass rollback verification.")
			advance("rollback_failed", "The new container and the rollback both failed verification.")
			return
		}
		a.installEvent(job, "rollback", "succeeded", "The previous application image is healthy again.")
		advance("rolled_back", "The new container failed verification. The previous version is healthy again.")
	}
}

func (a *Agent) isApproved(job journal) bool {
	release, err := a.readRelease()
	return err == nil && release.Target() == job.Request.Target
}

func (a *Agent) saveLocked(next journal) error {
	if err := writeAtomicJSON(a.journalPath(), next); err != nil {
		return err
	}
	a.state = &next
	return nil
}

func writeAtomicJSON(path string, value any) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".updater-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if err := json.NewEncoder(file).Encode(value); err != nil {
		_ = file.Close()
		return err
	}
	syncErr := file.Sync()
	if err := file.Close(); err != nil {
		return err
	}
	if syncErr != nil {
		return syncErr
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	directory, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"code": code})
}
