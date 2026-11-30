package composeupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var githubRepositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

const (
	releaseAssetName  = "release.arm64.json"
	discoveryCacheTTL = time.Minute
	discoveryTimeout  = 12 * time.Second
)

type githubMilestone struct {
	Tag        string `json:"tag_name"`
	Draft      bool   `json:"draft"`
	Prerelease bool   `json:"prerelease"`
	Assets     []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"assets"`
}

type releaseDiscovery struct {
	client *http.Client
	base   string
	token  string
}

type discoveryAttempt struct {
	done chan struct{}
	err  error
}

func (a *Agent) ConfigureReleaseDiscovery(token string) {
	if a.cfg.ReleaseSource == "" {
		return
	}
	a.discovery = &releaseDiscovery{
		base:  "https://api.github.com/repos/" + a.cfg.ReleaseSource,
		token: strings.TrimSpace(token),
		client: &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil {
					return errors.New("invalid GitHub asset redirect")
				}
				if req.URL.Host != "api.github.com" {
					req.Header.Del("Authorization")
				}
				return nil
			},
		},
	}
	a.officialDiscovery = &releaseDiscovery{client: a.discovery.client, base: "https://api.github.com/repos/Wei-Shaw/sub2api"}
}

func (a *Agent) refreshDiscoveredRelease(ctx context.Context, force bool) error {
	if a.discovery == nil {
		return nil
	}
	a.discoveryMu.Lock()
	if active := a.discoveryActive; active != nil {
		a.discoveryMu.Unlock()
		select {
		case <-active.done:
			return active.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if !force && time.Since(a.discoveryAt) < discoveryCacheTTL {
		err := a.discoveryErr
		a.discoveryMu.Unlock()
		return err
	}
	active := &discoveryAttempt{done: make(chan struct{})}
	a.discoveryActive = active
	a.discoveryMu.Unlock()

	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discoveryTimeout)
	defer cancel()
	type officialResult struct {
		version string
		err     error
	}
	officialDone := make(chan officialResult, 1)
	go func() {
		if a.officialDiscovery == nil {
			officialDone <- officialResult{}
			return
		}
		version, err := a.officialDiscovery.latestOfficialRelease(checkCtx)
		officialDone <- officialResult{version, err}
	}()
	err := a.discovery.refresh(checkCtx, a.cfg)
	if err == nil {
		if release, readErr := a.readRelease(); readErr == nil {
			a.recordEvents(Event{ID: "install:discovered:" + release.Target(), Source: "install", Version: release.Version,
				OperationID: release.Version, Stage: "discovery", Status: "succeeded", Message: "The site discovered a published manifest with a pinned image.",
				URL: release.MilestoneURL(), OccurredAt: time.Now().UTC()})
		}
	}
	official := <-officialDone
	a.discoveryMu.Lock()
	if official.err == nil {
		a.officialVersion = official.version
	}
	a.officialErr = official.err
	a.discoveryAt, a.discoveryErr = time.Now(), err
	a.discoveryActive = nil
	active.err = err
	close(active.done)
	a.discoveryMu.Unlock()
	return err
}

func (a *Agent) DiscoverReleases(ctx context.Context) {
	if a.discovery == nil {
		return
	}
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		err := a.refreshDiscoveredRelease(ctx, false)
		if err != nil && ctx.Err() == nil {
			log.Printf("custom release discovery: %s", err)
		}
		auditCtx, stopAudit := context.WithTimeout(ctx, time.Minute)
		if err := a.discovery.workflowHistory(auditCtx, a.cfg.ReleaseSource, a.cfg.ActionsSince, a.recordEvents); err != nil && ctx.Err() == nil {
			log.Print("could not refresh GitHub Actions release history")
		}
		stopAudit()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d releaseDiscovery) refresh(ctx context.Context, cfg HostConfig) error {
	var bestVersion string
	var bestAsset int64
	for page := 1; ; page++ {
		if page > 20 {
			return errors.New("release listing exceeds the discovery limit")
		}
		var entries []githubMilestone
		more, err := d.get(ctx, fmt.Sprintf("/releases?per_page=100&page=%d", page), "application/vnd.github+json", func(body io.Reader) error {
			decoder := json.NewDecoder(io.LimitReader(body, 16<<20))
			if err := decoder.Decode(&entries); err != nil {
				return err
			}
			if entries == nil || decoder.Decode(new(any)) != io.EOF {
				return errors.New("expected a single release list")
			}
			return nil
		})
		if err != nil {
			return err
		}
		for _, entry := range entries {
			version, tagged := strings.CutPrefix(entry.Tag, "v")
			if entry.Draft || entry.Prerelease || !tagged || !milestoneVersion(version) ||
				(bestVersion != "" && !newerVersion(version, bestVersion)) {
				continue
			}
			for _, asset := range entry.Assets {
				if asset.Name == releaseAssetName && asset.ID > 0 {
					bestVersion, bestAsset = version, asset.ID
					break
				}
			}
		}
		if !more {
			break
		}
	}
	current, err := readManifest(cfg.ManifestPath, cfg.ImageRepository)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("the local manifest could not be validated")
	}
	if err == nil && milestoneVersion(current.Version) &&
		(bestAsset == 0 || newerVersion(current.Version, bestVersion)) {
		if err := os.Remove(cfg.ManifestPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("could not withdraw the unpublished milestone manifest")
		}
		current = Release{}
	}
	if bestAsset == 0 || (current.Version != "" && !newerVersion(bestVersion, current.Version)) {
		return nil
	}
	var next Release
	_, err = d.get(ctx, fmt.Sprintf("/releases/assets/%d", bestAsset), "application/octet-stream", func(body io.Reader) error {
		return DecodeJSON(body, &next)
	})
	if err != nil {
		return err
	}
	if next.Version != bestVersion || next.RollbackFrom != "" || next.Validate(cfg.ImageRepository) != nil {
		return errors.New("invalid milestone manifest")
	}
	if err := writeAtomicJSON(cfg.ManifestPath, next); err != nil {
		return errors.New("could not record the milestone manifest")
	}
	return nil
}

func (d releaseDiscovery) get(ctx context.Context, path, accept string, decode func(io.Reader) error) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	if err != nil {
		return false, errors.New("could not create GitHub release request")
	}
	req.Header.Set("Accept", accept)
	if d.token != "" {
		req.Header.Set("Authorization", "Bearer "+d.token)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return false, errors.New("GitHub release request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("GitHub release API returned HTTP %d", resp.StatusCode)
	}
	if err := decode(resp.Body); err != nil {
		return false, errors.New("invalid GitHub release response")
	}
	return strings.Contains(resp.Header.Get("Link"), `rel="next"`), nil
}
