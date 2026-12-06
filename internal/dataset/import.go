package dataset

import (
	"bufio"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Ephigenia/imdb-cli/internal/store"
)

var required = map[string][]string{
	store.DatasetBasics:  {"tconst", "titleType", "primaryTitle", "originalTitle", "isAdult", "startYear", "endYear", "runtimeMinutes", "genres"},
	store.DatasetAkas:    {"titleId", "title", "region", "language"},
	store.DatasetRatings: {"tconst", "averageRating", "numVotes"},
	store.DatasetEpisode: {"tconst", "parentTconst", "seasonNumber", "episodeNumber"},
}

var inserts = map[string]string{
	store.DatasetBasics: `INSERT INTO titles VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
	store.DatasetAkas: `INSERT INTO aliases(title_id,title,region,language,search_title)
		SELECT ?,?,?,?,? WHERE EXISTS(SELECT 1 FROM titles WHERE tconst=?)`,
	store.DatasetRatings: `INSERT INTO ratings SELECT ?,?,? WHERE EXISTS(SELECT 1 FROM titles WHERE tconst=?)`,
	store.DatasetEpisode: `INSERT INTO episodes(tconst,parent_tconst,season_number,episode_number)
		SELECT ?,?,?,? WHERE EXISTS(SELECT 1 FROM titles WHERE tconst=?)
		AND EXISTS(SELECT 1 FROM titles WHERE tconst=?)`,
}

func ValidID(id string) bool {
	if !strings.HasPrefix(id, "tt") || len(id) <= 2 {
		return false
	}
	for _, c := range id[2:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

const (
	// maxTSVLineBytes caps a single dataset TSV line.
	maxTSVLineBytes = 8 * 1024 * 1024
	// commitEveryRows bounds transaction size during imports.
	commitEveryRows = 10_000
	// progressEveryRows is how often import progress is reported.
	progressEveryRows = 100_000
)

// IMDb TSV uses literal quotes, not CSV quoting or multiline records.
func Import(ctx context.Context, db *sql.DB, path, name string, progress io.Writer) (stats store.Dataset, err error) {
	stats.Name = name
	fields, ok := required[name]
	if !ok {
		return stats, fmt.Errorf("unknown dataset %q", name)
	}
	f, err := os.Open(path)
	if err != nil {
		return stats, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return stats, err
	}
	defer func() { err = errors.Join(err, zr.Close()) }()
	scanner := bufio.NewScanner(zr)
	scanner.Buffer(make([]byte, 64*1024), maxTSVLineBytes)
	if !scanner.Scan() {
		if scanner.Err() != nil {
			return stats, scanner.Err()
		}
		return stats, fmt.Errorf("%s: missing header", name)
	}
	header := strings.Split(scanner.Text(), "\t")
	columns := make(map[string]int, len(header))
	for i, col := range header {
		if _, exists := columns[col]; exists {
			return stats, fmt.Errorf("%s: duplicate column %q", name, col)
		}
		columns[col] = i
	}
	for _, col := range fields {
		if _, ok := columns[col]; !ok {
			return stats, fmt.Errorf("%s: missing required column %q", name, col)
		}
	}
	var tx *sql.Tx
	var stmt *sql.Stmt
	defer func() {
		if stmt != nil {
			err = errors.Join(err, stmt.Close())
		}
		if tx != nil {
			err = errors.Join(err, tx.Rollback())
		}
	}()
	startBatch := func() error {
		tx, err = db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		stmt, err = tx.PrepareContext(ctx, inserts[name])
		return err
	}
	if err := startBatch(); err != nil {
		return stats, err
	}
	line := 1
	for scanner.Scan() {
		line++
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		row := strings.Split(scanner.Text(), "\t")
		if len(row) != len(header) {
			return stats, fmt.Errorf("%s line %d: expected %d columns, got %d", name, line, len(header), len(row))
		}
		if !utf8.ValidString(scanner.Text()) {
			stats.Skipped++
			continue
		}
		get := func(key string) string {
			value := row[columns[key]]
			if value == `\N` {
				return ""
			}
			return value
		}
		args, valid := values(name, get)
		if !valid {
			stats.Skipped++
			continue
		}
		result, err := stmt.ExecContext(ctx, args...)
		if err != nil {
			return stats, fmt.Errorf("%s line %d: %w", name, line, err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return stats, err
		}
		stats.Rows += n
		if n == 0 {
			stats.Skipped++
		}
		if stats.Rows > 0 && stats.Rows%commitEveryRows == 0 && n > 0 {
			if err := stmt.Close(); err != nil {
				return stats, err
			}
			stmt = nil
			if err := tx.Commit(); err != nil {
				return stats, err
			}
			tx = nil
			if stats.Rows%progressEveryRows == 0 {
				if _, err := fmt.Fprintf(progress, "%s: %d rows imported\n", name, stats.Rows); err != nil {
					return stats, fmt.Errorf("report import progress: %w", err)
				}
			}
			if err := startBatch(); err != nil {
				return stats, err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return stats, fmt.Errorf("%s: read gzip/TSV: %w", name, err)
	}
	if stats.Rows == 0 && name == store.DatasetBasics {
		return stats, fmt.Errorf("%s: no valid titles", name)
	}
	if err := stmt.Close(); err != nil {
		return stats, err
	}
	stmt = nil
	err = tx.Commit()
	tx = nil
	return stats, err
}

func values(name string, get func(string) string) ([]any, bool) {
	switch name {
	case store.DatasetBasics:
		id, title, original := get("tconst"), get("primaryTitle"), get("originalTitle")
		adult, a := integer(get("isAdult"))
		start, b := integer(get("startYear"))
		end, c := integer(get("endYear"))
		runtime, d := integer(get("runtimeMinutes"))
		if !ValidID(id) || title == "" || get("titleType") == "" || !a || !b || !c || !d ||
			(adult != nil && *adult != 0 && *adult != 1) {
			return nil, false
		}
		return []any{id, get("titleType"), title, original, adult, start, end, runtime, get("genres"), strings.ToLower(title), strings.ToLower(original)}, true
	case store.DatasetAkas:
		id, title := get("titleId"), get("title")
		return []any{id, title, get("region"), get("language"), strings.ToLower(title), id}, ValidID(id) && title != ""
	case store.DatasetRatings:
		id := get("tconst")
		votes, valid := integer(get("numVotes"))
		var rating *float64
		if raw := get("averageRating"); raw != "" {
			n, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 10 {
				return nil, false
			}
			rating = &n
		}
		return []any{id, rating, votes, id}, valid && ValidID(id)
	case store.DatasetEpisode:
		id, parent := get("tconst"), get("parentTconst")
		season, a := integer(get("seasonNumber"))
		episode, b := integer(get("episodeNumber"))
		return []any{id, parent, season, episode, id, parent}, a && b && ValidID(id) && ValidID(parent)
	}
	return nil, false
}

func integer(raw string) (*int64, bool) {
	if raw == "" {
		return nil, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}
