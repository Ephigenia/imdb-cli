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
	Aliases bool
	Ratings bool
	Force   bool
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

func (u Updater) Update(ctx context.Context, options UpdateOptions) (store.Status, error) {
	var status store.Status
	if err := os.MkdirAll(u.Cache, 0700); err != nil {
		return status, err
	}
	lockPath := filepath.Join(u.Cache, ".update.lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return status, fmt.Errorf("acquire update lock (if no update is running, remove %s): %w", lockPath, err)
	}
	lock.Close()
	defer os.Remove(lockPath)
	staging, err := os.CreateTemp(u.Cache, ".snapshot-*.sqlite")
	if err != nil {
		return status, err
	}
	path := staging.Name()
	if err := staging.Close(); err != nil {
		os.Remove(path)
		return status, err
	}
	defer os.Remove(path)
	defer os.Remove(path + "-journal")
	db, err := store.Create(ctx, path)
	if err != nil {
		return status, err
	}
	defer db.Close()
	names := []string{"title.basics"}
	if options.Aliases {
		names = append(names, "title.akas")
	}
	if options.Ratings {
		names = append(names, "title.ratings")
	}
	for _, name := range names {
		archive, err := u.download(ctx, name+".tsv.gz", options.Force)
		if err != nil {
			return status, err
		}
		fmt.Fprintf(u.Progress, "Importing %s...\n", name)
		stats, err := Import(ctx, db, archive, name, u.Progress)
		if err != nil {
			return status, fmt.Errorf("import %s: %w", name, err)
		}
		status.Datasets = append(status.Datasets, stats)
		fmt.Fprintf(u.Progress, "%s: imported %d, skipped %d invalid/unmatched rows\n", name, stats.Rows, stats.Skipped)
	}
	status.ImportedAt = time.Now().UTC().Format(time.RFC3339)
	fmt.Fprintln(u.Progress, "Building search indexes...")
	if err := store.Finish(ctx, db, status); err != nil {
		return status, err
	}
	if err := db.Close(); err != nil {
		return status, err
	}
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
	fmt.Fprintf(u.Progress, "Downloading/checking %s...\n", name)
	resp, err := u.Client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && (v.ETag != "" || v.LastModified != "") {
		fmt.Fprintf(u.Progress, "%s unchanged; using cached archive\n", name)
		return path, nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %s", name, resp.Status)
	}
	temp, err := os.CreateTemp(dir, ".download-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(temp.Name())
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
	defer os.Remove(meta.Name())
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
