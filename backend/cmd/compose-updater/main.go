//go:build unix

package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/composeupdate"
	"golang.org/x/sys/unix"
)

func main() {
	configPath := flag.String("config", "/etc/linkapi-updater/config.json", "host updater configuration file")
	flag.Parse()
	if err := run(*configPath); err != nil {
		log.Fatal(err)
	}
}

func run(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	var cfg composeupdate.HostConfig
	err = composeupdate.DecodeJSON(file, &cfg)
	_ = file.Close()
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(cfg.StateDir, "updater.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("another updater is using this state directory")
	}

	agent, err := composeupdate.NewAgent(cfg)
	if err != nil {
		return err
	}
	listener, err := listen(cfg.SocketPath, cfg.SocketGID)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	var discoveryDone chan struct{}
	if cfg.ReleaseSource != "" {
		agent.ConfigureReleaseDiscovery(os.Getenv("LINKAPI_RELEASE_TOKEN"))
		discoveryDone = make(chan struct{})
		go func() {
			defer close(discoveryDone)
			agent.DiscoverReleases(ctx)
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		agent.Run(ctx)
	}()

	server := &http.Server{
		Handler: agent.Handler(), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 20 * time.Second, MaxHeaderBytes: 4096,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	select {
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		err = server.Shutdown(shutdown)
	case err = <-errCh:
		cancel()
	}
	<-done
	if discoveryDone != nil {
		<-discoveryDone
	}
	return err
}

func listen(path string, gid int) (*net.UnixListener, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, err
	}
	if err := os.Chown(dir, -1, gid); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0750); err != nil {
		return nil, err
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("updater socket path is occupied by a non-socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chown(path, -1, gid); err != nil {
		_ = listener.Close()
		return nil, err
	}
	if err := os.Chmod(path, 0660); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}
