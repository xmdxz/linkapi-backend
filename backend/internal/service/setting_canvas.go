package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"golang.org/x/net/http/httpguts"
)

const SettingKeyCanvas = "canvas_settings"

type CanvasSettings struct {
	Enabled bool   `json:"enabled"`
	Origin  string `json:"origin"`
}

func (s *SettingService) IsCanvasRechargeEnabled(ctx context.Context) bool {
	values, err := s.settingRepo.GetMultiple(ctx, []string{SettingPaymentEnabled, SettingBalancePayDisabled})
	return err == nil && values[SettingPaymentEnabled] == "true" && values[SettingBalancePayDisabled] != "true"
}

func (settings *CanvasSettings) validate() error {
	settings.Origin = strings.TrimRight(strings.TrimSpace(settings.Origin), "/")
	if settings.Origin != "" {
		parsed, err := url.Parse(settings.Origin)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || !httpguts.ValidHostHeader(parsed.Host) ||
			strings.ContainsAny(settings.Origin, "#?*%\\") || parsed.User != nil || parsed.Path != "" || strings.Contains(parsed.Host, ":") {
			return infraerrors.BadRequest("INVALID_CANVAS_ORIGIN", "Canvas URL must be an HTTPS origin without a port or path")
		}
		settings.Origin = "https://" + strings.ToLower(parsed.Host)
	}
	if settings.Enabled && settings.Origin == "" {
		return infraerrors.BadRequest("CANVAS_SETTINGS_REQUIRED", "Enabling Canvas requires an HTTPS origin")
	}
	return nil
}

func decodeCanvasSettings(raw string) (CanvasSettings, error) {
	settings := CanvasSettings{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &settings); err != nil {
			return CanvasSettings{}, err
		}
	}
	err := settings.validate()
	return settings, err
}

func (s *SettingService) GetCanvasSettings(ctx context.Context) (CanvasSettings, error) {
	raw, err := s.settingRepo.GetValue(ctx, SettingKeyCanvas)
	if err != nil && !errors.Is(err, ErrSettingNotFound) {
		return CanvasSettings{}, err
	}
	return decodeCanvasSettings(raw)
}

func (s *SettingService) UpdateCanvasSettings(ctx context.Context, settings CanvasSettings) (CanvasSettings, error) {
	if err := settings.validate(); err != nil {
		return CanvasSettings{}, err
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		return CanvasSettings{}, err
	}
	if err := s.settingRepo.SetMultiple(ctx, map[string]string{SettingKeyCanvas: string(raw)}); err != nil {
		return CanvasSettings{}, err
	}
	if s.onUpdate != nil {
		s.onUpdate()
	}
	return settings, nil
}
