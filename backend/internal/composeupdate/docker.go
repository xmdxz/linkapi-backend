package composeupdate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

var errSwitchHealth = errors.New("running container image or version differs from the approved release")

type dockerDeployment struct {
	cfg HostConfig
}

func (d dockerDeployment) compose(ctx context.Context, capture bool, args ...string) ([]byte, error) {
	cfg := d.cfg
	base := []string{"compose", "--project-directory", cfg.ProjectDir, "--project-name", cfg.ProjectName}
	if cfg.EnvFile != "" {
		base = append(base, "--env-file", cfg.EnvFile)
	}
	for _, file := range cfg.ComposeFiles {
		base = append(base, "--file", file)
	}
	if _, err := os.Stat(cfg.imageOverride()); err == nil {
		base = append(base, "--file", cfg.imageOverride())
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return runDocker(ctx, capture, append(base, args...)...)
}

func (d dockerDeployment) Running(ctx context.Context) (installedImage, error) {
	result, err := d.compose(ctx, true, "ps", "--status", "running", "-q", d.cfg.serviceName())
	if err != nil {
		return installedImage{}, err
	}
	ids := strings.Fields(string(result))
	if len(ids) != 1 || !containerIDPattern.MatchString(ids[0]) {
		return installedImage{}, errors.New("expected exactly one running application container")
	}
	id := ids[0]
	info, err := runDocker(ctx, true, "inspect", "--format", "{{.Image}}", id)
	if err != nil {
		return installedImage{}, err
	}
	imageID := strings.TrimSpace(string(info))
	if !validImageID(imageID) {
		return installedImage{}, errors.New("invalid running container image ID")
	}
	url := "http://127.0.0.1:" + strconv.Itoa(d.cfg.HealthPort) + "/health"
	health, err := runDocker(ctx, true, "exec", id, "wget", "-q", "-T", "5", "-O", "-", url)
	if err != nil {
		return installedImage{}, err
	}
	var healthInfo struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(health, &healthInfo); err != nil || healthInfo.Status != "ok" || !versionPattern.MatchString(healthInfo.Version) {
		return installedImage{}, errors.New("could not determine the healthy container version")
	}
	return installedImage{ID: imageID, Version: healthInfo.Version}, nil
}

func validImageID(id string) bool {
	digest, ok := strings.CutPrefix(id, "sha256:")
	return ok && shaPattern.MatchString(digest)
}

func (d dockerDeployment) PinPrevious(ctx context.Context, id string) (string, error) {
	if !validImageID(id) {
		return "", errors.New("invalid previous image ID")
	}
	tag := "linkapi-backend-rollback:" + strings.TrimPrefix(id, "sha256:")
	_, err := runDocker(ctx, false, "image", "tag", id, tag)
	return tag, err
}

func (d dockerDeployment) Pull(ctx context.Context, release Release) (string, error) {
	if err := release.Validate(d.cfg.ImageRepository); err != nil {
		return "", err
	}
	if _, err := runDocker(ctx, false, "image", "pull", release.Image); err != nil {
		return "", err
	}
	raw, err := runDocker(ctx, true, "image", "inspect", "--format", "{{.Id}} {{json .Config.Labels}}", release.Image)
	if err != nil {
		return "", err
	}
	id, labelsJSON, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
	var labels map[string]string
	if !validImageID(id) || json.Unmarshal([]byte(labelsJSON), &labels) != nil ||
		labels[LabelVersion] != release.Version || labels[LabelCommit] != release.Commit || labels[LabelBaseline] != release.Baseline {
		return "", errors.New("image labels do not match the approved manifest")
	}
	return id, nil
}

func (d dockerDeployment) Switch(ctx context.Context, ref string, want installedImage) error {
	if !validImageID(want.ID) || !versionPattern.MatchString(want.Version) {
		return errors.New("invalid recorded image to run")
	}
	imageID, err := runDocker(ctx, true, "image", "inspect", "--format", "{{.Id}}", ref)
	if err != nil || strings.TrimSpace(string(imageID)) != want.ID {
		return errors.New("recorded image is missing or changed")
	}
	serviceName := d.cfg.serviceName()
	override := map[string]any{"services": map[string]any{serviceName: map[string]string{"image": ref}}}
	if err := writeAtomicJSON(d.cfg.imageOverride(), override); err != nil {
		return err
	}
	_, err = d.compose(ctx, false, "up", "-d", "--no-deps", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "180", serviceName)
	if err != nil {
		return err
	}
	running, err := d.Running(ctx)
	if err != nil || running != want {
		return errSwitchHealth
	}
	return nil
}

func runDocker(ctx context.Context, capture bool, args ...string) ([]byte, error) {
	var out bytes.Buffer
	command := exec.CommandContext(ctx, "docker", args...)
	if capture {
		command.Stdout = &out
	}
	// Compose may report interpolated configuration in errors. Return the
	// operation's exit status and keep its output out of the public update API.
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("docker %s: %w", args[0], err)
	}
	if out.Len() > maxJSON {
		return nil, errors.New("docker returned too much metadata")
	}
	return out.Bytes(), nil
}
