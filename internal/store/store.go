package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const Filename = "imdb.sqlite"

// Dataset names recorded in the snapshot status metadata. search gates
// optional features on their presence; dataset keys imports by them.
const (
	DatasetBasics  = "title.basics"
	DatasetAkas    = "title.akas"
	DatasetRatings = "title.ratings"
	DatasetEpisode = "title.episode"
)

type Dataset struct {
	Name    string `json:"name"`
	Rows    int64  `json:"rows"`
	Skipped int64  `json:"skipped"`
}

type Status struct {
	ImportedAt string    `json:"imported_at"`
	Datasets   []Dataset `json:"datasets"`
}

// Capabilities reports which optional snapshot features are available,
// derived from the dataset names recorded at import time.
type Capabilities struct {
	Aliases  bool
	Ratings  bool
	Episodes bool
}

// Capabilities derives feature availability from the imported datasets.
func (s Status) Capabilities() Capabilities {
	var c Capabilities
	for _, d := range s.Datasets {
		switch d.Name {
		case DatasetAkas:
			c.Aliases = true
		case DatasetRatings:
			c.Ratings = true
		case DatasetEpisode:
			c.Episodes = true
		}
	}
	return c
}

const schema = `
CREATE TABLE metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE titles (
	tconst TEXT PRIMARY KEY,
	title_type TEXT NOT NULL,
	primary_title TEXT NOT NULL,
	original_title TEXT NOT NULL,
	is_adult INTEGER,
	start_year INTEGER,
	end_year INTEGER,
	runtime_minutes INTEGER,
	genres TEXT NOT NULL,
	search_primary TEXT NOT NULL,
	search_original TEXT NOT NULL
);
CREATE TABLE aliases (
	title_id TEXT NOT NULL REFERENCES titles(tconst),
	title TEXT NOT NULL,
	region TEXT NOT NULL,
	language TEXT NOT NULL,
	search_title TEXT NOT NULL
);
CREATE TABLE ratings (
	tconst TEXT PRIMARY KEY REFERENCES titles(tconst),
	average_rating REAL,
	num_votes INTEGER
);
CREATE TABLE episodes (
	tconst TEXT PRIMARY KEY REFERENCES titles(tconst),
	parent_tconst TEXT NOT NULL REFERENCES titles(tconst),
	season_number INTEGER,
	episode_number INTEGER
);
PRAGMA user_version = 2;
`

func Create(ctx context.Context, path string) (*sql.DB, error) {
	db, err := connect(path, false)
	if err != nil {
		return nil, err
	}
	if _, err = db.ExecContext(ctx, `PRAGMA synchronous=NORMAL; PRAGMA cache_size=-32768;`+schema); err != nil {
		return nil, errors.Join(fmt.Errorf("create database: %w", err), db.Close())
	}
	return db, nil
}

func Open(ctx context.Context, cache string) (*sql.DB, error) {
	db, err := connect(filepath.Join(cache, Filename), true)
	if err != nil {
		return nil, err
	}
	var version int
	if err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return nil, errors.Join(fmt.Errorf("open local snapshot (run imdb update first): %w", err), db.Close())
	}
	if version != 2 {
		return nil, errors.Join(fmt.Errorf("unsupported snapshot schema %d; run imdb update", version), db.Close())
	}
	return db, nil
}

func connect(path string, readonly bool) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(abs)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	u := url.URL{Scheme: "file", Path: uriPath}
	if readonly {
		u.RawQuery = "mode=ro&immutable=1"
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func Finish(ctx context.Context, db *sql.DB, status Status) error {
	_, err := db.ExecContext(ctx, `
CREATE INDEX titles_year ON titles(start_year);
CREATE INDEX titles_type ON titles(title_type);
CREATE INDEX aliases_title_region ON aliases(title_id, region);
CREATE INDEX episodes_parent ON episodes(parent_tconst);
CREATE VIRTUAL TABLE title_fts USING fts5(
	search_primary, search_original, content='titles', content_rowid='rowid',
	tokenize='trigram case_sensitive 1'
);
INSERT INTO title_fts(title_fts) VALUES('rebuild');
CREATE VIRTUAL TABLE alias_fts USING fts5(
	search_title, content='aliases', content_rowid='rowid',
	tokenize='trigram case_sensitive 1'
);
INSERT INTO alias_fts(alias_fts) VALUES('rebuild');
ANALYZE;
`)
	if err != nil {
		return fmt.Errorf("build search indexes: %w", err)
	}
	data, err := json.Marshal(status)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('status',?)", string(data))
	return err
}

func ReadStatus(ctx context.Context, db *sql.DB) (Status, error) {
	var s Status
	var data string
	if err := db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='status'").Scan(&data); err != nil {
		return s, fmt.Errorf("read snapshot status: %w", err)
	}
	if err := json.Unmarshal([]byte(data), &s); err != nil {
		return s, fmt.Errorf("decode snapshot status: %w", err)
	}
	return s, nil
}
