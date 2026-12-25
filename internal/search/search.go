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
	query, args := buildQuery(q, o, caps)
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

// matchExprs returns the predicates and bind arguments that match the
// normalized query q against titles and aliases. Three strategies exist:
// --exact compares whole lowercased strings, queries of at least
// ftsMinRunes runes use the trigram FTS indexes, and anything shorter
// falls back to instr() substring scans.
func matchExprs(q string, exact bool) (titleMatch string, titleArgs []any, aliasMatch string, aliasArgs []any) {
	switch {
	case exact:
		return "lower(t.search_primary)=? OR lower(t.search_original)=?", []any{q, q},
			"lower(a.search_title)=?", []any{q}
	case utf8.RuneCountInString(q) >= ftsMinRunes:
		phrase := `"` + strings.ReplaceAll(q, `"`, `""`) + `"`
		return "t.rowid IN (SELECT rowid FROM title_fts WHERE title_fts MATCH ?)", []any{phrase},
			"a.rowid IN (SELECT rowid FROM alias_fts WHERE alias_fts MATCH ?)", []any{phrase}
	default:
		return "instr(t.search_primary,?)>0 OR instr(t.search_original,?)>0", []any{q, q},
			"instr(a.search_title,?)>0", []any{q}
	}
}

// buildHits returns the body of the hits CTE: candidate title IDs with a
// relevance rank and the matching alias title, if any. Ranks drive the
// default ordering: 0 exact tconst, 1 exact primary title, 2 exact
// original title, 3 substring/FTS match or episode listing, 4 alias match.
func buildHits(q string, o Options) (string, []any) {
	var query string
	var args []any
	if q == "" {
		// --parent without a query lists every episode of the series.
		query = `SELECT e.tconst,3 AS rank,NULL AS matched_alias FROM episodes e WHERE e.parent_tconst=?`
		args = append(args, o.ParentTconst)
	} else {
		titleMatch, titleArgs, aliasMatch, aliasArgs := matchExprs(q, o.Exact)
		rank := `CASE WHEN t.tconst=? THEN 0 WHEN t.search_primary=? THEN 1
			WHEN t.search_original=? THEN 2 ELSE 3 END`
		if o.Exact {
			rank = `CASE WHEN t.tconst=? THEN 0 WHEN lower(t.search_primary)=? THEN 1
				WHEN lower(t.search_original)=? THEN 2 ELSE 3 END`
		}
		query = `SELECT t.tconst,` + rank + ` AS rank,NULL AS matched_alias
			FROM titles t WHERE t.tconst=? OR (` + titleMatch + `)`
		args = append(args, q, q, q, q)
		args = append(args, titleArgs...)
		if o.IncludeAliases {
			query += ` UNION ALL SELECT a.title_id,4,MIN(a.title) FROM aliases a WHERE (` + aliasMatch + `)`
			args = append(args, aliasArgs...)
			if o.Region != "" {
				query += " AND a.region=?"
				args = append(args, strings.ToUpper(o.Region))
			}
			query += " GROUP BY a.title_id"
		}
	}
	return query, args
}

// buildFilters returns the WHERE clauses derived from the option filters,
// each prefixed with " AND ", plus their bind arguments.
func buildFilters(o Options) (string, []any) {
	var query strings.Builder
	var args []any
	if !o.IncludeAdult {
		query.WriteString(" AND t.is_adult=0")
	}
	if len(o.Types) > 0 {
		query.WriteString(" AND t.title_type IN (" + placeholders(len(o.Types)) + ")")
		for _, titleType := range o.Types {
			args = append(args, titleType)
		}
	}
	if o.Year >= 0 {
		query.WriteString(" AND t.start_year=?")
		args = append(args, o.Year)
	}
	if o.YearRange {
		query.WriteString(" AND t.start_year>=? AND t.start_year<=?")
		args = append(args, o.YearFrom, o.YearTo)
	}
	if len(o.Genres) > 0 {
		// Genres are stored comma-separated; wrap both sides in commas so
		// each requested genre matches whole entries only.
		query.WriteString(" AND (" + strings.Repeat("instr(','||lower(t.genres)||',',','||?||',')>0 OR ", len(o.Genres)-1) +
			"instr(','||lower(t.genres)||',',','||?||',')>0)")
		for _, genre := range o.Genres {
			args = append(args, strings.ToLower(genre))
		}
	}
	if o.Region != "" {
		query.WriteString(" AND EXISTS(SELECT 1 FROM aliases a WHERE a.title_id=t.tconst AND a.region=?)")
		args = append(args, strings.ToUpper(o.Region))
	}
	if o.ParentTconst != "" {
		query.WriteString(" AND EXISTS(SELECT 1 FROM episodes e WHERE e.tconst=t.tconst AND e.parent_tconst=?)")
		args = append(args, o.ParentTconst)
	}
	if o.Season >= 0 {
		query.WriteString(" AND EXISTS(SELECT 1 FROM episodes e WHERE e.tconst=t.tconst AND e.season_number=?)")
		args = append(args, o.Season)
	}
	if o.MinVotes > 0 {
		query.WriteString(" AND r.num_votes>=?")
		args = append(args, o.MinVotes)
	}
	if o.MinRatingSet {
		query.WriteString(" AND r.average_rating>=?")
		args = append(args, o.MinRating)
	}
	return query.String(), args
}

// orderClause maps --sort to a deterministic ORDER BY; ties always break
// on primary title then tconst. The default orders by relevance rank and,
// when no type filter is requested, prefers movies within the same rank.
func orderClause(sort string, types []string) string {
	switch sort {
	case "votes":
		return " ORDER BY r.num_votes IS NULL,r.num_votes DESC,t.search_primary,t.tconst"
	case "rating":
		return " ORDER BY r.average_rating IS NULL,r.average_rating DESC,t.search_primary,t.tconst"
	case "year":
		return " ORDER BY t.start_year IS NULL,t.start_year DESC,t.search_primary,t.tconst"
	case "title":
		return " ORDER BY t.search_primary,t.tconst"
	default:
		if len(types) == 0 {
			return " ORDER BY m.rank,CASE WHEN t.title_type='movie' THEN 0 ELSE 1 END,t.start_year DESC,t.search_primary,t.tconst"
		}
		return " ORDER BY m.rank,t.start_year DESC,t.search_primary,t.tconst"
	}
}

// buildQuery assembles the full search statement: a hits CTE of ranked
// candidates, deduplicated per title in matches, projected and filtered
// against titles/ratings/episodes, ordered, and limited.
func buildQuery(q string, o Options, caps store.Capabilities) (string, []any) {
	episodeFields, episodeJoin := episodeProjection(caps.Episodes)
	hits, args := buildHits(q, o)
	query := `WITH hits AS (` + hits + `), matches AS (
		SELECT tconst,MIN(rank) AS rank,MIN(matched_alias) AS matched_alias FROM hits GROUP BY tconst
	) SELECT ` + titleProjection + episodeFields + `m.matched_alias FROM matches m
	JOIN titles t ON t.tconst=m.tconst LEFT JOIN ratings r ON r.tconst=t.tconst` +
		episodeJoin + ` WHERE 1=1`
	filters, filterArgs := buildFilters(o)
	query += filters
	args = append(args, filterArgs...)
	query += orderClause(o.Sort, o.Types) + " LIMIT ?"
	args = append(args, o.Limit)
	return query, args
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// buildGetQuery assembles the single-title lookup from fixed projection
// fragments; the title ID is bound as the only parameter.
func buildGetQuery(caps store.Capabilities) string {
	episodeFields, episodeJoin := episodeProjection(caps.Episodes)
	return "SELECT " + titleProjection + episodeFields + `NULL FROM titles t
		LEFT JOIN ratings r ON r.tconst=t.tconst` + episodeJoin + ` WHERE t.tconst=?`
}

func Get(ctx context.Context, db *sql.DB, caps store.Capabilities, id string) (Title, error) {
	if !imdbid.Valid(id) {
		return Title{}, fmt.Errorf("invalid IMDb title ID %q (expected tt followed by digits)", id)
	}
	row := db.QueryRowContext(ctx, buildGetQuery(caps), id)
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
