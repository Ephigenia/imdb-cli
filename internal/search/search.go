package search

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/Ephigenia/imdb-cli/internal/imdbid"
	"github.com/Ephigenia/imdb-cli/internal/store"
)

var ErrNotFound = errors.New("title not found")

const (
	// MinLimit and MaxLimit bound the --limit flag and Options.Limit.
	MinLimit = 1
	MaxLimit = 1000
	// ftsMinRunes is the shortest query routed through the trigram FTS
	// index; shorter queries fall back to instr() substring scans.
	ftsMinRunes = 3
)

type Options struct {
	Query          string
	Types          []string
	Year           int
	YearFrom       int
	YearTo         int
	YearRange      bool
	Genres         []string
	Region         string
	ParentTconst   string
	Season         int // -1 when unset
	IncludeAdult   bool
	IncludeAliases bool
	Exact          bool
	MinVotes       int64
	MinRating      float64
	MinRatingSet   bool
	Sort           string
	Limit          int
}

type Title struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	OriginalTitle  string   `json:"original_title"`
	Type           string   `json:"type"`
	Adult          *bool    `json:"is_adult"`
	StartYear      *int64   `json:"start_year"`
	EndYear        *int64   `json:"end_year"`
	RuntimeMinutes *int64   `json:"runtime_minutes"`
	SeasonNumber   *int64   `json:"season_number"`
	EpisodeNumber  *int64   `json:"episode_number"`
	Genres         []string `json:"genres"`
	Rating         *float64 `json:"rating"`
	Votes          *int64   `json:"votes"`
	MatchedAlias   *string  `json:"matched_alias"`
	URL            string   `json:"url"`
	Query          string   `json:"query,omitempty"`
}

const titleProjection = `t.tconst,t.primary_title,t.original_title,t.title_type,t.is_adult,
	t.start_year,t.end_year,t.runtime_minutes,t.genres,r.average_rating,r.num_votes,`

func episodeProjection(imported bool) (string, string) {
	if imported {
		return `e.season_number,e.episode_number,`, ` LEFT JOIN episodes e ON e.tconst=t.tconst`
	}
	return `NULL,NULL,`, ""
}

// ValidateFilters checks every option rule that does not involve the
// query. It is the single owner of these rules; the CLI surfaces its
// errors as usage errors.
func (o Options) ValidateFilters() error {
	if o.Limit < MinLimit || o.Limit > MaxLimit {
		return errors.New("--limit must be between 1 and 1000")
	}
	if o.MinVotes < 0 {
		return errors.New("--min-votes must be nonnegative")
	}
	if o.Year < -1 || o.YearFrom < 0 || o.YearTo < 0 {
		return errors.New("--year must be a nonnegative year or FROM..TO range")
	}
	if o.YearRange && o.YearFrom > o.YearTo {
		return errors.New("--year range start must not exceed its end")
	}
	if o.Season < -1 {
		return errors.New("--season must be nonnegative")
	}
	if math.IsNaN(o.MinRating) || math.IsInf(o.MinRating, 0) || o.MinRating < 0 || o.MinRating > 10 {
		return errors.New("--min-rating must be between 0 and 10")
	}
	if o.Sort != "" && o.Sort != "votes" && o.Sort != "rating" && o.Sort != "year" && o.Sort != "title" {
		return errors.New("--sort must be votes, rating, year, or title")
	}
	if o.Region != "" && !o.IncludeAliases {
		return errors.New("--region requires --include-aliases")
	}
	if o.ParentTconst != "" && !imdbid.Valid(o.ParentTconst) {
		return errors.New("--parent must be an IMDb title ID (tt followed by digits)")
	}
	return nil
}

// Validate checks all option rules, including the query/parent requirement.
func (o Options) Validate() error {
	if err := o.ValidateFilters(); err != nil {
		return err
	}
	q := strings.TrimSpace(o.Query)
	if q == "" && o.ParentTconst == "" {
		return errors.New("search query must not be empty")
	}
	if q == "" && o.Exact {
		return errors.New("--exact requires a search query")
	}
	return nil
}

// requireCapabilities rejects options whose features are missing from the
// local snapshot.
func (o Options) requireCapabilities(caps store.Capabilities) error {
	if o.IncludeAliases && !caps.Aliases {
		return errors.New("aliases are not imported; run imdb update --aliases")
	}
	if (o.MinVotes > 0 || o.MinRatingSet) && !caps.Ratings {
		return errors.New("ratings are not imported; run imdb update --ratings")
	}
	if (o.ParentTconst != "" || o.Season >= 0) && !caps.Episodes {
		return errors.New("episode relationships are not imported; run imdb update")
	}
	return nil
}

func Search(ctx context.Context, db *sql.DB, caps store.Capabilities, o Options) (results []Title, retErr error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	if err := o.requireCapabilities(caps); err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(o.Query))
	episodeFields, episodeJoin := episodeProjection(caps.Episodes)
	titleMatch := "instr(t.search_primary,?)>0 OR instr(t.search_original,?)>0"
	aliasMatch := "instr(a.search_title,?)>0"
	titleArgs := []any{q, q}
	aliasArgs := []any{q}
	if o.Exact {
		titleMatch = "lower(t.search_primary)=? OR lower(t.search_original)=?"
		aliasMatch = "lower(a.search_title)=?"
	} else if utf8.RuneCountInString(q) >= ftsMinRunes {
		phrase := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		titleMatch = "t.rowid IN (SELECT rowid FROM title_fts WHERE title_fts MATCH ?)"
		aliasMatch = "a.rowid IN (SELECT rowid FROM alias_fts WHERE alias_fts MATCH ?)"
		titleArgs = []any{phrase}
		aliasArgs = []any{phrase}
	}
	// Hits are ranked for default relevance ordering: 0 exact tconst,
	// 1 exact primary title, 2 exact original title, 3 substring/FTS or
	// episode listing, 4 alias match.
	query := `WITH hits AS (`
	var args []any
	if q == "" {
		query += `SELECT e.tconst,3 AS rank,NULL AS matched_alias FROM episodes e WHERE e.parent_tconst=?`
		args = append(args, o.ParentTconst)
	} else {
		rank := `CASE WHEN t.tconst=? THEN 0 WHEN t.search_primary=? THEN 1
			WHEN t.search_original=? THEN 2 ELSE 3 END`
		if o.Exact {
			rank = `CASE WHEN t.tconst=? THEN 0 WHEN lower(t.search_primary)=? THEN 1
				WHEN lower(t.search_original)=? THEN 2 ELSE 3 END`
		}
		query += `SELECT t.tconst,` + rank + ` AS rank,NULL AS matched_alias
			FROM titles t WHERE t.tconst=? OR (` + titleMatch + `)`
		args = append(args, q, q, q, q)
		args = append(args, titleArgs...)
	}
	if o.IncludeAliases && q != "" {
		query += ` UNION ALL SELECT a.title_id,4,MIN(a.title) FROM aliases a WHERE (` + aliasMatch + `)`
		args = append(args, aliasArgs...)
		if o.Region != "" {
			query += " AND a.region=?"
			args = append(args, strings.ToUpper(o.Region))
		}
		query += " GROUP BY a.title_id"
	}
	query += `), matches AS (
		SELECT tconst,MIN(rank) AS rank,MIN(matched_alias) AS matched_alias FROM hits GROUP BY tconst
	) SELECT ` + titleProjection + episodeFields + `m.matched_alias FROM matches m
	JOIN titles t ON t.tconst=m.tconst LEFT JOIN ratings r ON r.tconst=t.tconst` +
		episodeJoin + ` WHERE 1=1`
	if !o.IncludeAdult {
		query += " AND t.is_adult=0"
	}
	types := o.Types
	if len(types) > 0 {
		query += " AND t.title_type IN (" + placeholders(len(types)) + ")"
		for _, titleType := range types {
			args = append(args, titleType)
		}
	}
	if o.Year >= 0 {
		query += " AND t.start_year=?"
		args = append(args, o.Year)
	}
	if o.YearRange {
		query += " AND t.start_year>=?"
		args = append(args, o.YearFrom)
		query += " AND t.start_year<=?"
		args = append(args, o.YearTo)
	}
	genres := o.Genres
	if len(genres) > 0 {
		query += " AND (" + strings.Repeat("instr(','||lower(t.genres)||',',','||?||',')>0 OR ", len(genres)-1) +
			"instr(','||lower(t.genres)||',',','||?||',')>0)"
		for _, genre := range genres {
			args = append(args, strings.ToLower(genre))
		}
	}
	if o.Region != "" {
		query += " AND EXISTS(SELECT 1 FROM aliases a WHERE a.title_id=t.tconst AND a.region=?)"
		args = append(args, strings.ToUpper(o.Region))
	}
	if o.ParentTconst != "" {
		query += " AND EXISTS(SELECT 1 FROM episodes e WHERE e.tconst=t.tconst AND e.parent_tconst=?)"
		args = append(args, o.ParentTconst)
	}
	if o.Season >= 0 {
		query += " AND EXISTS(SELECT 1 FROM episodes e WHERE e.tconst=t.tconst AND e.season_number=?)"
		args = append(args, o.Season)
	}
	if o.MinVotes > 0 {
		query += " AND r.num_votes>=?"
		args = append(args, o.MinVotes)
	}
	if o.MinRatingSet {
		query += " AND r.average_rating>=?"
		args = append(args, o.MinRating)
	}
	switch o.Sort {
	case "votes":
		query += " ORDER BY r.num_votes IS NULL,r.num_votes DESC,t.search_primary,t.tconst"
	case "rating":
		query += " ORDER BY r.average_rating IS NULL,r.average_rating DESC,t.search_primary,t.tconst"
	case "year":
		query += " ORDER BY t.start_year IS NULL,t.start_year DESC,t.search_primary,t.tconst"
	case "title":
		query += " ORDER BY t.search_primary,t.tconst"
	default:
		query += " ORDER BY m.rank,t.start_year DESC,t.search_primary,t.tconst"
	}
	query += " LIMIT ?"
	args = append(args, o.Limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search snapshot: %w", err)
	}

	defer func() { retErr = errors.Join(retErr, rows.Close()) }()
	results = make([]Title, 0)
	for rows.Next() {
		title, err := scan(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, title)
	}
	return results, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func Get(ctx context.Context, db *sql.DB, caps store.Capabilities, id string) (Title, error) {
	if !imdbid.Valid(id) {
		return Title{}, fmt.Errorf("invalid IMDb title ID %q (expected tt followed by digits)", id)
	}
	episodeFields, episodeJoin := episodeProjection(caps.Episodes)
	row := db.QueryRowContext(ctx, "SELECT "+titleProjection+episodeFields+`NULL FROM titles t
		LEFT JOIN ratings r ON r.tconst=t.tconst`+episodeJoin+` WHERE t.tconst=?`, id)
	title, err := scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Title{}, fmt.Errorf("%w: %s in local snapshot", ErrNotFound, id)
	}
	return title, err
}

type scanner interface {
	Scan(...any) error
}

func scan(row scanner) (Title, error) {
	var t Title
	var genres string
	err := row.Scan(&t.ID, &t.Title, &t.OriginalTitle, &t.Type, &t.Adult,
		&t.StartYear, &t.EndYear, &t.RuntimeMinutes, &genres, &t.Rating, &t.Votes,
		&t.SeasonNumber, &t.EpisodeNumber, &t.MatchedAlias)
	t.Genres = []string{}
	if genres != "" {
		t.Genres = strings.Split(genres, ",")
	}
	t.URL = "https://www.imdb.com/title/" + t.ID + "/"
	return t, err
}
