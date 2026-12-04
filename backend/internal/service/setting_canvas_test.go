package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type canvasSettingGroupReader map[int64]*Group

func (groups canvasSettingGroupReader) GetByID(_ context.Context, id int64) (*Group, error) {
	if group := groups[id]; group != nil {
		return group, nil
	}
	return nil, ErrGroupNotFound
}

func TestCanvasSettingsPersistAndControlPublicEntry(t *testing.T) {
	repo := &contentModerationTestSettingRepo{values: map[string]string{}}
	svc := NewSettingService(repo, &config.Config{})
	svc.SetDefaultSubscriptionGroupReader(canvasSettingGroupReader{
		27: {Platform: PlatformOpenAI, Status: StatusActive, AllowImageGeneration: true},
		57: {Platform: PlatformOpenAI, Status: StatusActive, AllowImageGeneration: true},
		60: {Platform: PlatformOpenAI, Status: StatusActive, AllowImageGeneration: true},
		99: {Platform: PlatformOpenAI, Status: StatusActive},
	})
	updates := 0
	svc.SetOnUpdateCallback(func() { updates++ })
	ctx := t.Context()
	initial, err := svc.GetCanvasSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, CanvasSettings{GroupIDs: []int64{}}, initial)
	for _, invalid := range []CanvasSettings{
		{Enabled: true, Origin: "http://canvas.example.test", GroupIDs: []int64{27}},
		{Enabled: true, Origin: "https://canvas.example.test/path", GroupIDs: []int64{27}},
		{Enabled: true, Origin: "https://canvas.example.test", GroupIDs: []int64{27, 27}},
		{Enabled: true, Origin: "https://canvas.example.test", GroupIDs: []int64{99}},
		{Enabled: true, Origin: "https://canvas.example.test"},
	} {
		_, err := svc.UpdateCanvasSettings(ctx, invalid)
		require.Error(t, err)
	}
	require.Zero(t, updates)
	saved, err := svc.UpdateCanvasSettings(ctx, CanvasSettings{Enabled: true, Origin: "https://Canvas.Example.Test/", GroupIDs: []int64{27, 57, 60}})
	require.NoError(t, err)
	require.Equal(t, "https://canvas.example.test", saved.Origin)
	require.Equal(t, 1, updates)
	loaded, err := svc.GetCanvasSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved, loaded)
	public, err := svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.Equal(t, saved.Origin, public.CanvasOrigin)
	saved.Enabled = false
	_, err = svc.UpdateCanvasSettings(ctx, saved)
	require.NoError(t, err)
	public, err = svc.GetPublicSettings(ctx)
	require.NoError(t, err)
	require.Empty(t, public.CanvasOrigin)
}
