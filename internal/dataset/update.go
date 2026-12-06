package dataset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Ephigenia/imdb-cli/internal/store"
)

type Updater struct {
	Cache    string
	BaseURL  string
	Client   *http.Client
	Progress io.Writer
}

type UpdateOptions struct {
	Aliases     bool
	Ratings     bool
	Force       bool
	DropAliases bool
	DropRatings bool
}

type validators struct {
	ETag         string `json:"etag"`
	LastModified string `json:"last_modified"`
}

func NewUpdater(cache string, progress io.Writer) Updater {
	return Updater{
		Cache: cache, BaseURL: "https://datasets.imdbws.com", Progress: progress,
		Client: &http.Client{
			Timeout: 60 * time.Minute,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 30 * time.Second,
			},
		},
	}
}

func (u Updater) Update(ctx context.Context, options UpdateOptions) (status store.Status, retErr error) {
	if options.Aliases && options.DropAliases {
		return status, errors.New("--aliases and --no-aliases cannot be used together")
	}
	if options.Ratings && options.DropRatings {
		return status, errors.New("--ratings and --no-ratings cannot be used together")
	}
	if err := os.MkdirAll(u.Cache, 0700); err != nil {
		return status, err
	}
	lockPath := filepath.Join(u.Cache, ".update.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return status, fmt.Errorf("acquire update lock (if no update is running, remove %s): %w", lockPath, err)
	}
	defer func() {
		if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			retErr = errors.Join(retErr, fmt.Errorf("remove update lock: %w", err))
		}
	}()
	if err := lock.Close(); err != nil {
		return status, fmt.Errorf("close update lock: %w", err)
	}
	aliases, ratings := options.Aliases, options.Ratings
	oldPath := filepath.Join(u.Cache, store.Filename)
	if !options.DropAliases || !options.DropRatings {
		if _, err := os.Stat(oldPath); err == nil {
			oldDB, err := store.Open(ctx, u.Cache)
			if err != nil {
				return status, fmt.Errorf("inspect existing snapshot: %w", err)
			}
			oldStatus, readErr := store.ReadStatus(ctx, oldDB)
			closeErr := oldDB.Close()
			if err := errors.Join(readErr, closeErr); err != nil {
				return status, fmt.Errorf("inspect existing snapshot: %w", err)
			}
			for _, dataset := range oldStatus.Datasets {
				switch dataset.Name {
				case store.DatasetAkas:
					aliases = aliases || !options.DropAliases
				case store.DatasetRatings:
					ratings = ratings || !options.DropRatings
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return status, fmt.Errorf("inspect existing snapshot: %w", err)
		}
	}
	staging, err := os.CreateTemp(u.Cache, ".snapshot-*.sqlite")
	if err != nil {
		return status, err
	}
	path := staging.Name()
	if err := staging.Close(); err != nil {
		return status, errors.Join(err, os.Remove(path))
	}
	defer func() {
		for _, path := range []string{path, path + "-journal"} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				retErr = errors.Join(retErr, fmt.Errorf("remove staging file %s: %w", path, err))
			}
		}
	}()
	db, err := store.Create(ctx, path)
	if err != nil {
		return status, err
	}
	defer func() {
		if db != nil {
			retErr = errors.Join(retErr, db.Close())
		}
	}()
	names := []string{store.DatasetBasics, store.DatasetEpisode}
	if aliases {
		names = append(names, store.DatasetAkas)
	}
	if ratings {
		names = append(names, store.DatasetRatings)
	}
	for _, name := range names {
		archive, err := u.download(ctx, name+".tsv.gz", options.Force)
		if err != nil {
			return status, err
		}
		if _, err := fmt.Fprintf(u.Progress, "Importing %s...\n", name); err != nil {
			return status, fmt.Errorf("report import progress: %w", err)
		}
		stats, err := Import(ctx, db, archive, name, u.Progress)
		if err != nil {
			return status, fmt.Errorf("import %s: %w", name, err)
		}
		status.Datasets = append(status.Datasets, stats)
		if _, err := fmt.Fprintf(u.Progress, "%s: imported %d, skipped %d invalid/unmatched rows\n", name, stats.Rows, stats.Skipped); err != nil {
			return status, fmt.Errorf("report import progress: %w", err)
		}
	}
	status.ImportedAt = time.Now().UTC().Format(time.RFC3339)
	if _, err := fmt.Fprintln(u.Progress, "Building search indexes..."); err != nil {
		return status, fmt.Errorf("report index progress: %w", err)
	}
	if err := store.Finish(ctx, db, status); err != nil {
		return status, err
	}
	if err := db.Close(); err != nil {
		return status, err
	}
	db = nil
	f, err := os.OpenFile(path, os.O_RDWR, 0600)
	if err != nil {
		return status, err
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if err := errors.Join(syncErr, closeErr, ctx.Err()); err != nil {
		return status, err
	}
	if err := os.Rename(path, filepath.Join(u.Cache, store.Filename)); err != nil {
		return status, fmt.Errorf("activate snapshot: %w", err)
	}
	return status, nil
}

func (u Updater) download(ctx context.Context, name string, force bool) (string, error) {
	dir := filepath.Join(u.Cache, "downloads")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	metaPath := path + ".json"
	var v validators
	if !force {
		if _, err := os.Stat(path); err == nil {
			data, err := os.ReadFile(metaPath)
			if err == nil {
				if err := json.Unmarshal(data, &v); err != nil {
					return "", fmt.Errorf("read cache validators (retry with --force): %w", err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return "", err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.BaseURL+"/"+name, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "imdb-cli/0.1 (local non-commercial dataset search)")
	req.Header.Set("Accept-Encoding", "identity")
	if v.ETag != "" {
		req.Header.Set("If-None-Match", v.ETag)
	}
	if v.LastModified != "" {
		req.Header.Set("If-Modified-Since", v.LastModified)
	}
	if _, err := fmt.Fprintf(u.Progress, "Downloading/checking %s...\n", name); err != nil {
		return "", fmt.Errorf("report download progress: %w", err)
	}
	resp, err := u.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified && (v.ETag != "" || v.LastModified != "") {
		if _, err := fmt.Fprintf(u.Progress, "%s unchanged; using cached archive\n", name); err != nil {
			return "", fmt.Errorf("report download progress: %w", err)
		}
		return path, nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %s", name, resp.Status)
	}
	temp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	n, copyErr := io.Copy(temp, resp.Body)
	closeErr := temp.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return "", fmt.Errorf("download %s: expected %d bytes, received %d", name, resp.ContentLength, n)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return "", err
	}
	data, err := json.Marshal(validators{ETag: resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified")})
	if err != nil {
		return "", err
	}
	meta, err := os.CreateTemp(dir, ".validators-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(meta.Name()) }()
	_, writeErr := meta.Write(data)
	closeErr = meta.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return "", err
	}
	if err := os.Rename(meta.Name(), metaPath); err != nil {
		return "", err
	}
	return path, nil
}
