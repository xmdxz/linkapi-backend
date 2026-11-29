package service

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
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

func TestCustomUpdateForwardsForceToHost(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "updater.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.Query().Get("force")
		_, _ = w.Write([]byte(`{}`))
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	updater := NewUpdateService(nil, nil, "0.2.26-c.1.1", "release")
	updater.configureCustomUpdate(socket)
	for _, force := range []bool{false, true} {
		info, err := updater.CheckUpdate(context.Background(), force)
		if err != nil || info.Warning != "" || info.UpdateMode != "compose" {
			t.Fatalf("unexpected custom update response: %+v, %v", info, err)
		}
		if sent := <-requests; (sent == "true") != force {
			t.Fatalf("force=%v: sent %q", force, sent)
		}
	}
}
