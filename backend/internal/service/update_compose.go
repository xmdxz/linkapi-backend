package service

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var ErrCustomUpdateOnly = infraerrors.BadRequest("CUSTOM_UPDATE_ONLY", "This build uses the custom Docker release channel.")

func (s *UpdateService) configureCustomUpdate(socket string) {
	s.customBuild = true
	if socket != "" {
		s.composeUpdater = composeupdate.NewClient(socket)
	}
}

func (s *UpdateService) CurrentVersion() string { return s.currentVersion }

func (s *UpdateService) DispatchUpstream(ctx context.Context) error {
	if s.composeUpdater != nil {
		err := s.composeUpdater.DispatchUpstream(ctx)
		if err == nil {
			return nil
		}
		var status *composeupdate.ClientError
		if errors.As(err, &status) {
			switch status.Code {
			case "UPSTREAM_DISPATCH_THROTTLED":
				return infraerrors.TooManyRequests(status.Code, "Wait before triggering another upstream sync.")
			case "UPSTREAM_DISPATCH_FAILED":
				return infraerrors.ServiceUnavailable(status.Code, "GitHub did not confirm the upstream workflow request.")
			}
		}
	}
	return infraerrors.ServiceUnavailable("UPSTREAM_DISPATCH_DISABLED", "The host updater is unavailable or workflow dispatch is not configured.")
}

func (s *UpdateService) UpdateMode() string {
	switch {
	case s.composeUpdater != nil:
		return "compose"
	case s.customBuild:
		return "disabled"
	default:
		return ""
	}
}

func (s *UpdateService) checkCustomUpdate(ctx context.Context, force bool) *UpdateInfo {
	info := &UpdateInfo{
		CurrentVersion: s.currentVersion, LatestVersion: s.currentVersion,
		BuildType: s.buildType, UpdateMode: s.UpdateMode(),
	}
	if s.composeUpdater == nil {
		info.Warning = "The host updater is not configured."
		return info
	}
	check, err := s.composeUpdater.Check(ctx, s.currentVersion, force)
	if err != nil {
		info.Warning = "The host updater is temporarily unavailable."
		return info
	}
	info.Warning = check.Warning
	info.CustomReleaseURL = check.CustomReleaseURL
	info.UpdateOperation = check.Operation
	info.UpstreamCheck = check.Upstream
	if check.Blocking != nil && check.Blocking.Status == "failed" {
		if safe, ok := safeUpdateEvent(*check.Blocking); ok {
			info.Blocking = &safe
		}
	}
	if check.Release != nil {
		info.HasUpdate = true
		info.LatestVersion = check.Release.Version
		info.UpdateTarget = check.Release.Target()
		info.ReleaseInfo = &ReleaseInfo{
			Name: check.Release.Version, Body: check.Release.Notes,
			PublishedAt: check.Release.PublishedAt.Format(time.RFC3339),
			HTMLURL:     check.Release.MilestoneURL(),
		}
	}
	return info
}

func (s *UpdateService) StartComposeUpdate(ctx context.Context, input composeupdate.StartRequest) (composeupdate.Operation, error) {
	if s.composeUpdater == nil {
		return composeupdate.Operation{}, ErrCustomUpdateOnly
	}
	input.Current = s.currentVersion
	if !input.Valid() {
		return composeupdate.Operation{}, infraerrors.BadRequest("INVALID_UPDATE_REQUEST", "Refresh the release information before starting an update.")
	}
	result, err := s.composeUpdater.Start(ctx, input)
	return result, composeUpdaterError(err)
}

func (s *UpdateService) ComposeUpdateStatus(ctx context.Context, id string) (composeupdate.Operation, error) {
	if s.composeUpdater == nil {
		return composeupdate.Operation{}, ErrCustomUpdateOnly
	}
	result, err := s.composeUpdater.Status(ctx, id)
	return result, composeUpdaterError(err)
}

func composeUpdaterError(err error) error {
	if err == nil {
		return nil
	}
	var status *composeupdate.ClientError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusConflict:
			if status.Code == "UPDATE_BUSY" {
				return ErrSystemOperationBusy
			}
			return infraerrors.Conflict("UPDATE_TARGET_CHANGED", "The approved release changed. Refresh to review the new release.")
		case http.StatusNotFound:
			return infraerrors.NotFound("UPDATE_NOT_FOUND", "Update operation not found.")
		}
	}
	return infraerrors.ServiceUnavailable("UPDATER_UNAVAILABLE", "The host updater is temporarily unavailable.")
}
