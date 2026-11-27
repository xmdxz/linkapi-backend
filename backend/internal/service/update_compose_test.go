package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
)

func TestCustomUpdateWithoutSocketKeepsOfficialUpdaterDisabled(t *testing.T) {
	ctx := context.Background()
	// A nil GitHub client intentionally makes any fallback to official assets fail.
	updater := NewUpdateService(nil, nil, "0.1.176-custom.1", "release")
	updater.configureCustomUpdate("")
	info, err := updater.CheckUpdate(ctx, true)
	if err != nil || info.UpdateMode != "disabled" || info.HasUpdate || info.LatestVersion != info.CurrentVersion {
		t.Fatalf("unexpected custom update status: %#v, %v", info, err)
	}
	_, startErr := updater.StartComposeUpdate(ctx, composeupdate.StartRequest{})
	for _, err := range []error{updater.PerformUpdate(ctx), updater.Rollback(), updater.RollbackToVersion(ctx, "0.1.175"), startErr} {
		if !errors.Is(err, ErrCustomUpdateOnly) {
			t.Fatalf("unexpected update error: %v", err)
		}
	}
}
