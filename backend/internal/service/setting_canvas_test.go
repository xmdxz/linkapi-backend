package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestCanvasSettingsPersistAndControlPublicEntry(t *testing.T) {
	repo := &contentModerationTestSettingRepo{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	updates := 0
	svc.SetOnUpdateCallback(func() { updates++ })
	ctx := t.Context()
	initial, err := svc.GetCanvasSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, CanvasSettings{}, initial)
	for _, invalid := range []CanvasSettings{
		{Enabled: true, Origin: "http://canvas.example.test"},
		{Enabled: true, Origin: "https://canvas.example.test/path"},
	} {
		_, err := svc.UpdateCanvasSettings(ctx, invalid)
		require.Error(t, err)
	}
	require.Zero(t, updates)
	saved, err := svc.UpdateCanvasSettings(ctx, CanvasSettings{Enabled: true, Origin: "https://Canvas.Example.Test/"})
	require.NoError(t, err)
	require.Equal(t, "https://canvas.example.test", saved.Origin)
	require.Equal(t, 1, updates)
	loaded, err := svc.GetCanvasSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
	require.NotContains(t, repo.values[SettingKeyCanvas], "group_ids")
	legacy, err := decodeCanvasSettings(`{"enabled":true,"origin":"https://canvas.example.test","group_ids":[27]}`)
	require.NoError(t, err)
	require.Equal(t, saved, legacy)
	public, err := svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved.Origin, public.CanvasOrigin)
	require.True(t, public.CanvasEnabled)
	saved.Enabled = false
	_, err = svc.UpdateCanvasSettings(ctx, saved)
	require.NoError(t, err)
	public, err = svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.Empty(t, public.CanvasOrigin)
	require.False(t, public.CanvasEnabled)
	_, err = svc.UpdateCanvasSettings(ctx, CanvasSettings{Enabled: true})
	require.NoError(t, err)
	public, err = svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.True(t, public.CanvasEnabled)
	require.Empty(t, public.CanvasOrigin)
}
