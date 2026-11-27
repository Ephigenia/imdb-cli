package cli

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/Ephigenia/imdb-cli/internal/dataset"
	"github.com/Ephigenia/imdb-cli/internal/search"
	"github.com/Ephigenia/imdb-cli/internal/store"
)

const help = `Usage: imdb [--cache-dir DIR] COMMAND [OPTIONS]

Commands:
  version             Show the build version
  update              Download basics and refresh the local snapshot
                      --aliases --ratings: add optional datasets
                      --no-aliases --no-ratings: drop optional datasets
                      --force: ignore cached HTTP validators
  search QUERY        Search titles; QUERY may be - to read queries from stdin
                      --type TYPE --year YEAR|FROM..TO --genre GENRE
                      --min-votes N --min-rating N --sort votes|rating|year|title
                      --exact --include-adult --include-aliases --region REGION
  random              Pick random titles using search filters
  get ID...           Look up one or more IMDb IDs, URLs, or IDs from stdin
  status              Show snapshot date and dataset counts
                      --max-age DURATION: fail if the snapshot is too old
  completion SHELL    Print shell completion for bash, zsh, or fish

Output options for search, random, and get:
  --format table|tsv|csv|json|jsonl|id (default table; --json is a shortcut)
  --fields FIELD,...  Select and order fields; use --no-header for delimited output
  -n LIMIT -t TYPE -y YEAR -q

Search examples:
  imdb search "spirited away"
  imdb search "the matrix" --type movie --year 1990..2000 --sort rating
  imdb search matrix --genre Sci-Fi --min-rating 7.5 --format tsv
  imdb search - --format jsonl < queries.txt
  imdb random --genre Horror --min-rating 7
  imdb search matrix --format id | xargs imdb get
  printf '%s\n' tt0133093 tt0245429 | imdb get -

The cache can be configured with IMDB_CACHE_DIR or --cache-dir.
Searches use local data and never download anything. IMDb data is for personal,
non-commercial use; see README for terms.
`

var version = "dev"

type ExitError struct {
	Code   int
	Err    error
	Silent bool
}

type UsageError struct {
	Err error
}

func (e *UsageError) Error() string { return e.Err.Error() }
func (e *UsageError) Unwrap() error { return e.Err }

func usage(err error) error { return &UsageError{Err: err} }

func (e *ExitError) Error() string { return e.Err.Error() }
func (e *ExitError) Unwrap() error { return e.Err }

func ExitCode(err error) int {
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	if err != nil {
		return 2
	}
	return 0
}

func IsSilent(err error) bool {
	var exitErr *ExitError
	return errors.As(err, &exitErr) && exitErr.Silent
}

func exit(code int, silent bool, message string) error {
	return &ExitError{Code: code, Err: errors.New(message), Silent: silent}
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(value string) error {
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item != "" {
			*s = append(*s, item)
		}
	}
	if len(*s) == 0 {
		return errors.New("value must not be empty")
	}
	return nil
}

func Run(ctx context.Context, args []string, out, stderr io.Writer) error {
	return RunWithIO(ctx, args, os.Stdin, out, stderr)
}

func RunWithIO(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) (retErr error) {
	cache := os.Getenv("IMDB_CACHE_DIR")
	if cache == "" {
		var err error
		cache, err = os.UserCacheDir()
		if err != nil {
			return fmt.Errorf("find user cache directory: %w", err)
		}
		cache = filepath.Join(cache, "imdb-cli")
	}
	global := flag.NewFlagSet("imdb", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	global.StringVar(&cache, "cache-dir", cache, "local dataset cache")
	if err := global.Parse(expandShortFlags(global, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, writeErr := io.WriteString(out, help)
			return writeErr
		}
		return usage(err)
	}
	args = global.Args()
	if len(args) == 0 || args[0] == "help" {
		_, err := io.WriteString(out, help)
		return err
	}
	command := args[0]
	if command == "completion" {
		if len(args) != 2 {
			return usage(errors.New("completion expects one shell: bash, zsh, or fish"))
		}
		if err := writeCompletion(out, args[1]); err != nil {
			return usage(err)
		}
		return nil
	}
	if command != "search" && command != "random" && command != "get" &&
		command != "update" && command != "status" && command != "version" {
		return usage(fmt.Errorf("unknown command %q; run imdb help", command))
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cache, "cache-dir", cache, "local dataset cache")
	jsonOutput := fs.Bool("json", false, "output JSON")
	format := fs.String("format", "table", "output format: table, tsv, csv, json, jsonl, id")
	fieldsArg := fs.String("fields", "", "comma-separated output fields")
	noHeader := fs.Bool("no-header", false, "omit delimited output headers")
	quiet := fs.Bool("quiet", false, "suppress output; return success only when results exist")
	fs.BoolVar(quiet, "q", false, "suppress output")

	var options search.Options
	options.Year = -1
	var update dataset.UpdateOptions
	var types, genres stringList
	yearArg := fs.String("year", "", "start year or inclusive FROM..TO range")
	fs.StringVar(yearArg, "y", "", "start year or inclusive range")
	limit := 20
	fs.IntVar(&limit, "limit", 20, "maximum results (1-1000)")
	fs.IntVar(&limit, "n", 20, "maximum results (1-1000)")
	fs.Var(&types, "type", "title type; repeat or comma-separate values")
	fs.Var(&types, "t", "title type")
	fs.Var(&genres, "genre", "exact genre; repeat or comma-separate values")
	fs.BoolVar(&options.IncludeAdult, "include-adult", false, "include adult and unknown-adult titles")
	fs.BoolVar(&options.IncludeAliases, "include-aliases", false, "search imported alternate titles")
	fs.StringVar(&options.Region, "region", "", "alias region; requires --include-aliases")
	fs.Int64Var(&options.MinVotes, "min-votes", 0, "minimum votes; requires imported ratings")
	fs.Float64Var(&options.MinRating, "min-rating", 0, "minimum IMDb rating (0-10); requires imported ratings")
	fs.StringVar(&options.Sort, "sort", "", "sort by votes, rating, year, or title")
	fs.BoolVar(&options.Exact, "exact", false, "match complete titles instead of substrings")
	fs.BoolVar(&update.Aliases, "aliases", false, "download and import alternate titles")
	fs.BoolVar(&update.Ratings, "ratings", false, "download and import ratings")
	fs.BoolVar(&update.DropAliases, "no-aliases", false, "remove aliases from the refreshed snapshot")
	fs.BoolVar(&update.DropRatings, "no-ratings", false, "remove ratings from the refreshed snapshot")
	fs.BoolVar(&update.Force, "force", false, "download even if the cached archive is unchanged")
	maxAge := fs.String("max-age", "", "fail if snapshot is older than this duration (e.g. 7d)")
	if err := parseInterspersed(fs, expandShortFlags(fs, args[1:])); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, writeErr := io.WriteString(out, help)
			return writeErr
		}
		return usage(err)
	}
	allowedFlags := map[string]bool{"cache-dir": true, "json": true}
	if command == "search" || command == "random" || command == "get" {
		for _, name := range []string{"format", "fields", "no-header", "quiet", "q"} {
			allowedFlags[name] = true
		}
	}
	switch command {
	case "search", "random":
		for _, name := range []string{
			"type", "t", "year", "y", "genre", "limit", "n", "include-adult",
			"include-aliases", "region", "min-votes", "min-rating", "sort", "exact",
		} {
			allowedFlags[name] = true
		}
	case "update":
		for _, name := range []string{"aliases", "ratings", "no-aliases", "no-ratings", "force"} {
			allowedFlags[name] = true
		}
	case "status":
		allowedFlags["max-age"] = true
		allowedFlags["quiet"] = true
		allowedFlags["q"] = true
	}
	var invalidFlag string
	fs.Visit(func(f *flag.Flag) {
		if !allowedFlags[f.Name] {
			invalidFlag = f.Name
		}
	})
	if invalidFlag != "" {
		return usage(fmt.Errorf("flag --%s is not valid for %s", invalidFlag, command))
	}
	if *jsonOutput {
		if *format != "table" && *format != "json" {
			return usage(errors.New("--json cannot be combined with a non-JSON --format"))
		}
		*format = "json"
	}
	if !validFormat(*format) {
		return usage(fmt.Errorf("unknown output format %q (choose table, tsv, csv, json, jsonl, or id)", *format))
	}
	if *fieldsArg != "" && len(parseFields(*fieldsArg)) == 0 {
		return usage(errors.New("--fields must contain at least one field"))
	}
	for _, field := range parseFields(*fieldsArg) {
		if !validField(field) {
			return usage(fmt.Errorf("unknown output field %q", field))
		}
	}
	limitSet := false
	yearSet := false
	maxAgeSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "min-rating" {
			options.MinRatingSet = true
		}
		if f.Name == "limit" || f.Name == "n" {
			limitSet = true
		}
		if f.Name == "year" || f.Name == "y" {
			yearSet = true
		}
		if f.Name == "max-age" {
			maxAgeSet = true
		}
	})
	options.Limit = limit
	options.Types = types
	options.Genres = genres
	if yearSet && *yearArg == "" {
		return usage(errors.New("--year must not be empty"))
	}
	if maxAgeSet && *maxAge == "" {
		return usage(errors.New("--max-age must not be empty"))
	}
	if limit < 1 || limit > 1000 {
		return usage(errors.New("--limit must be between 1 and 1000"))
	}
	if options.MinVotes < 0 {
		return usage(errors.New("--min-votes must be nonnegative"))
	}
	if math.IsNaN(options.MinRating) || math.IsInf(options.MinRating, 0) || options.MinRating < 0 || options.MinRating > 10 {
		return usage(errors.New("--min-rating must be between 0 and 10"))
	}
	if options.Region != "" && !options.IncludeAliases {
		return usage(errors.New("--region requires --include-aliases"))
	}
	if options.Sort != "" && options.Sort != "votes" && options.Sort != "rating" &&
		options.Sort != "year" && options.Sort != "title" {
		return usage(errors.New("--sort must be votes, rating, year, or title"))
	}
	if command == "random" && options.Sort != "" {
		return usage(errors.New("--sort cannot be used with random"))
	}
	if *yearArg != "" {
		if err := parseYear(*yearArg, &options); err != nil {
			return usage(err)
		}
	}
	if command == "search" || command == "random" {
		if command == "search" && fs.NArg() != 1 {
			return usage(errors.New("search expects one query; quote multi-word queries or use - to read from stdin"))
		}
		if command == "random" && fs.NArg() != 0 {
			return usage(errors.New("random does not accept a query"))
		}
		if command == "random" && options.Exact {
			return usage(errors.New("--exact cannot be used with random"))
		}
		if command == "random" && options.IncludeAliases && options.Region == "" {
			return usage(errors.New("--include-aliases requires --region with random"))
		}
		if command == "search" && fs.Arg(0) != "-" && strings.TrimSpace(fs.Arg(0)) == "" {
			return usage(errors.New("search query must not be empty"))
		}
	}
	if command == "get" && fs.NArg() > 0 && (fs.NArg() != 1 || fs.Arg(0) != "-") {
		for i := 0; i < fs.NArg(); i++ {
			if fs.Arg(i) == "-" {
				return usage(errors.New("use '-' as the only get argument when reading IDs from stdin"))
			}
		}
	}
	switch command {
	case "update":
		if fs.NArg() != 0 {
			return usage(errors.New("update does not accept positional arguments"))
		}
		status, err := dataset.NewUpdater(cache, stderr).Update(ctx, update)
		if err != nil {
			return err
		}
		return writeStatus(out, status, *jsonOutput)
	case "version":
		if fs.NArg() != 0 {
			return usage(errors.New("version does not accept positional arguments"))
		}
		if *jsonOutput {
			return writeJSON(out, struct {
				Version string `json:"version"`
			}{Version: version})
		}
		_, err := fmt.Fprintf(out, "imdb %s\n", version)
		return err
	case "status":
		if fs.NArg() != 0 {
			return usage(errors.New("status does not accept positional arguments"))
		}
		db, err := store.Open(ctx, cache)
		if err != nil {
			return err
		}
		status, readErr := store.ReadStatus(ctx, db)
		closeErr := db.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return err
		}
		if *maxAge != "" {
			age, err := parseDuration(*maxAge)
			if err != nil {
				return usage(fmt.Errorf("invalid --max-age: %w", err))
			}
			imported, err := time.Parse(time.RFC3339, status.ImportedAt)
			if err != nil {
				return fmt.Errorf("invalid snapshot import timestamp: %w", err)
			}
			if time.Since(imported) > age {
				if !*quiet {
					if err := writeStatus(out, status, *jsonOutput); err != nil {
						return err
					}
				}
				return exit(1, false, fmt.Sprintf("snapshot is older than %s", *maxAge))
			}
		}
		if *quiet {
			return nil
		}
		return writeStatus(out, status, *jsonOutput)
	case "search", "random":
		if command == "random" {
			options.Random = true
			if !limitSet {
				options.Limit = 1
			}
		}
		db, err := store.Open(ctx, cache)
		if err != nil {
			return err
		}
		defer func() { retErr = errors.Join(retErr, db.Close()) }()
		var results []search.Title
		if command == "random" {
			results, err = search.Search(ctx, db, options)
		} else if fs.Arg(0) == "-" {
			queries, readErr := readLines(in)
			if readErr != nil {
				return readErr
			}
			for _, query := range queries {
				found, searchErr := search.Search(ctx, db, withQuery(options, query))
				if searchErr != nil {
					return searchErr
				}
				for i := range found {
					found[i].Query = query
				}
				results = append(results, found...)
			}
		} else {
			options.Query = fs.Arg(0)
			results, err = search.Search(ctx, db, options)
		}
		if err != nil {
			return err
		}
		if len(results) == 0 {
			if *format == "json" && !*quiet {
				if err := writeResults(out, results, *format, parseFields(*fieldsArg), *noHeader, false); err != nil {
					return err
				}
			}
			return exit(1, true, "no results")
		}
		if *quiet {
			return nil
		}
		batch := command == "search" && fs.Arg(0) == "-"
		return writeResults(out, results, *format, parseFields(*fieldsArg), *noHeader, batch)
	case "get":
		ids := make([]string, 0)
		if fs.NArg() == 0 || fs.Arg(0) == "-" {
			var err error
			ids, err = readLines(in)
			if err != nil {
				return err
			}
		} else {
			ids = append(ids, fs.Args()...)
		}
		db, err := store.Open(ctx, cache)
		if err != nil {
			return err
		}
		defer func() { retErr = errors.Join(retErr, db.Close()) }()
		results := make([]search.Title, 0, len(ids))
		missing := 0
		for _, rawID := range ids {
			id, err := normalizeID(rawID)
			if err != nil {
				return usage(err)
			}
			title, err := search.Get(ctx, db, id)
			if errors.Is(err, search.ErrNotFound) {
				if _, writeErr := fmt.Fprintf(stderr, "imdb: %s\n", err); writeErr != nil {
					return fmt.Errorf("report missing title: %w", writeErr)
				}
				missing++
				continue
			}
			if err != nil {
				return err
			}
			results = append(results, title)
		}
		if len(results) > 0 && !*quiet {
			if *format == "json" && len(results) == 1 && len(ids) == 1 && *fieldsArg == "" {
				err = writeJSON(out, results[0])
			} else {
				err = writeResults(out, results, *format, parseFields(*fieldsArg), *noHeader, false)
			}
			if err != nil {
				return err
			}
		}
		if missing > 0 || len(results) == 0 {
			return exit(1, true, "one or more titles were not found")
		}
		return nil
	}
	return nil
}

func withQuery(options search.Options, query string) search.Options {
	options.Query = query
	return options
}

func parseInterspersed(fs *flag.FlagSet, args []string) error {
	var flags, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			positional = append(positional, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		if strings.Contains(name, "=") {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 >= len(args) {
			return fmt.Errorf("flag needs an argument: %s", arg)
		}
		i++
		flags = append(flags, args[i])
	}
	flags = append(flags, "--")
	return fs.Parse(append(flags, positional...))
}

func expandShortFlags(fs *flag.FlagSet, args []string) []string {
	var expanded []string
	afterDelimiter := false
	for _, arg := range args {
		if afterDelimiter {
			expanded = append(expanded, arg)
			continue
		}
		if arg == "--" {
			afterDelimiter = true
			expanded = append(expanded, arg)
			continue
		}
		if len(arg) < 3 || arg[0] != '-' || arg[1] == '-' || arg == "-h" {
			expanded = append(expanded, arg)
			continue
		}
		rest := arg[1:]
		if strings.Contains(rest, "=") {
			name := rest[:strings.IndexByte(rest, '=')]
			if fs.Lookup(name) != nil {
				expanded = append(expanded, arg)
				continue
			}
		}
		i := 0
		for i < len(rest) {
			name := rest[i : i+1]
			f := fs.Lookup(name)
			if f == nil {
				expanded = append(expanded, arg)
				break
			}
			if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
				expanded = append(expanded, "-"+name)
				i++
				continue
			}
			value := rest[i+1:]
			value = strings.TrimPrefix(value, "=")
			if value == "" {
				expanded = append(expanded, "-"+name)
			} else {
				expanded = append(expanded, "-"+name, value)
			}
			break
		}
	}
	return expanded
}

func parseYear(value string, options *search.Options) error {
	parts := strings.Split(value, "..")
	if len(parts) == 1 {
		year, err := strconv.Atoi(parts[0])
		if err != nil || year < 0 {
			return errors.New("--year must be a nonnegative year or FROM..TO range")
		}
		options.Year = year
		return nil
	}
	if len(parts) != 2 {
		return errors.New("--year range must use FROM..TO")
	}
	from, err1 := strconv.Atoi(parts[0])
	to, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || from < 0 || to < from {
		return errors.New("--year range must be nonnegative and ordered FROM..TO")
	}
	options.YearFrom, options.YearTo = from, to
	options.YearRange = true
	return nil
}

func parseDuration(value string) (time.Duration, error) {
	if strings.HasSuffix(value, "d") || strings.HasSuffix(value, "w") || strings.HasSuffix(value, "y") {
		unit := 24 * time.Hour
		if strings.HasSuffix(value, "w") {
			unit *= 7
		} else if strings.HasSuffix(value, "y") {
			unit *= 365
		}
		n, err := strconv.ParseFloat(value[:len(value)-1], 64)
		maxDuration := float64(int64(^uint64(0) >> 1))
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n*float64(unit) >= maxDuration {
			return 0, errors.New("expected a nonnegative duration such as 7d or 24h")
		}
		return time.Duration(n * float64(unit)), nil
	}
	duration, err := time.ParseDuration(value)
	if err != nil || duration < 0 {
		return 0, errors.New("expected a nonnegative duration such as 7d or 24h")
	}
	return duration, nil
}

func readLines(in io.Reader) ([]string, error) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	var lines []string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read stdin: %w", err)
	}
	return lines, nil
}

func normalizeID(value string) (string, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		u, err := url.Parse(value)
		if err != nil || (u.Hostname() != "imdb.com" && u.Hostname() != "www.imdb.com") {
			return "", fmt.Errorf("invalid IMDb title URL %q", value)
		}
		parts := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(parts) != 2 || parts[0] != "title" {
			return "", fmt.Errorf("invalid IMDb title URL %q", value)
		}
		value = parts[1]
	}
	if !dataset.ValidID(value) {
		return "", fmt.Errorf("invalid IMDb title ID %q (expected tt followed by digits or an IMDb title URL)", value)
	}
	return value, nil
}

var defaultFields = []string{"id", "title", "year", "type", "genres", "rating", "votes", "matched_alias", "url"}

func parseFields(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	var fields []string
	for _, field := range strings.Split(value, ",") {
		field = strings.TrimSpace(field)
		if field != "" {
			fields = append(fields, field)
		}
	}
	return fields
}

func validFormat(format string) bool {
	switch format {
	case "table", "tsv", "csv", "json", "jsonl", "id":
		return true
	default:
		return false
	}
}

func writeResults(out io.Writer, titles []search.Title, format string, fields []string, noHeader, batch bool) error {
	customFields := len(fields) > 0
	if len(fields) == 0 {
		fields = append([]string(nil), defaultFields...)
		if batch {
			fields = append([]string{"query"}, fields...)
		}
	}
	for _, field := range fields {
		if !validField(field) {
			return fmt.Errorf("unknown output field %q", field)
		}
	}
	if format == "id" {
		fields = []string{"id"}
	}
	if format == "json" && !customFields {
		return writeJSON(out, titles)
	}
	if format == "jsonl" && !customFields {
		encoder := json.NewEncoder(out)
		for _, title := range titles {
			if err := encoder.Encode(title); err != nil {
				return err
			}
		}
		return nil
	}
	if format == "json" || format == "jsonl" {
		records := make([]map[string]any, 0, len(titles))
		for _, title := range titles {
			record := make(map[string]any, len(fields))
			for _, field := range fields {
				record[field] = fieldValue(title, field)
			}
			records = append(records, record)
		}
		if format == "json" {
			return writeJSON(out, records)
		}
		encoder := json.NewEncoder(out)
		for _, record := range records {
			if err := encoder.Encode(record); err != nil {
				return err
			}
		}
		return nil
	}
	if format == "csv" {
		writer := csv.NewWriter(out)
		if !noHeader {
			if err := writer.Write(fields); err != nil {
				return err
			}
		}
		for _, title := range titles {
			if err := writer.Write(fieldStrings(title, fields)); err != nil {
				return err
			}
		}
		writer.Flush()
		return writer.Error()
	}
	if format == "table" {
		writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		if !noHeader {
			if _, err := fmt.Fprintln(writer, strings.ToUpper(strings.Join(fields, "\t"))); err != nil {
				return err
			}
		}
		for _, title := range titles {
			if _, err := fmt.Fprintln(writer, strings.Join(fieldStrings(title, fields), "\t")); err != nil {
				return err
			}
		}
		return writer.Flush()
	}
	for _, title := range titles {
		if _, err := fmt.Fprintln(out, strings.Join(fieldStrings(title, fields), "\t")); err != nil {
			return err
		}
	}
	return nil
}

func validField(field string) bool {
	switch field {
	case "query", "id", "title", "original_title", "year", "type", "is_adult",
		"start_year", "end_year", "runtime_minutes", "genres", "rating", "votes",
		"matched_alias", "url":
		return true
	default:
		return false
	}
}

func fieldValue(title search.Title, field string) any {
	switch field {
	case "query":
		return title.Query
	case "id":
		return title.ID
	case "title":
		return title.Title
	case "original_title":
		return title.OriginalTitle
	case "year":
		if title.StartYear == nil {
			return nil
		}
		year := number(title.StartYear)
		if title.EndYear != nil {
			year += "-" + number(title.EndYear)
		}
		if year == "-" {
			return nil
		}
		return year
	case "type":
		return title.Type
	case "is_adult":
		return title.Adult
	case "start_year":
		return title.StartYear
	case "end_year":
		return title.EndYear
	case "runtime_minutes":
		return title.RuntimeMinutes
	case "genres":
		return title.Genres
	case "rating":
		return title.Rating
	case "votes":
		return title.Votes
	case "matched_alias":
		return title.MatchedAlias
	case "url":
		return title.URL
	default:
		return nil
	}
}

func fieldStrings(title search.Title, fields []string) []string {
	values := make([]string, len(fields))
	for i, field := range fields {
		value := fieldValue(title, field)
		switch v := value.(type) {
		case nil:
			values[i] = "-"
		case string:
			values[i] = display(v)
		case []string:
			values[i] = display(strings.Join(v, ","))
		case *bool:
			if v != nil {
				values[i] = strconv.FormatBool(*v)
			} else {
				values[i] = "-"
			}
		case *int64:
			values[i] = number(v)
		case *float64:
			if v != nil {
				values[i] = strconv.FormatFloat(*v, 'f', 1, 64)
			} else {
				values[i] = "-"
			}
		case *string:
			if v != nil {
				values[i] = display(*v)
			} else {
				values[i] = "-"
			}
		default:
			values[i] = fmt.Sprint(v)
		}
	}
	return values
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func writeStatus(out io.Writer, status store.Status, asJSON bool) error {
	if asJSON {
		return writeJSON(out, status)
	}
	if _, err := fmt.Fprintf(out, "Local snapshot imported: %s\n", status.ImportedAt); err != nil {
		return err
	}
	for _, d := range status.Datasets {
		if _, err := fmt.Fprintf(out, "%s: %d rows (%d skipped)\n", d.Name, d.Rows, d.Skipped); err != nil {
			return err
		}
	}
	return nil
}

func writeCompletion(out io.Writer, shell string) error {
	var script string
	switch shell {
	case "bash":
		script = `_imdb() {
  local cur
  cur="${COMP_WORDS[COMP_CWORD]}"
  COMPREPLY=( $(compgen -W "version update search random get status completion --cache-dir --format --fields --json --no-header --quiet -q --type -t --year -y --genre --min-votes --min-rating --sort --exact --include-adult --include-aliases --region --limit -n --aliases --ratings --no-aliases --no-ratings --force --max-age" -- "$cur") )
}
complete -F _imdb imdb
`
	case "zsh":
		script = `#compdef imdb
_arguments '1:command:(version update search random get status completion)' '*:option:(--cache-dir --format --fields --json --no-header --quiet -q --type -t --year -y --genre --min-votes --min-rating --sort --exact --include-adult --include-aliases --region --limit -n --aliases --ratings --no-aliases --no-ratings --force --max-age)'
`
	case "fish":
		script = `complete -c imdb -f -a 'version update search random get status completion'
complete -c imdb -l cache-dir -r
complete -c imdb -l format -x -a 'table tsv csv json jsonl id'
complete -c imdb -l fields -r
complete -c imdb -l type -s t -r
complete -c imdb -l year -s y -r
complete -c imdb -l genre -r
complete -c imdb -l limit -s n -r
complete -c imdb -l min-votes -r
complete -c imdb -l min-rating -r
complete -c imdb -l sort -x -a 'votes rating year title'
complete -c imdb -l exact
complete -c imdb -l include-adult
complete -c imdb -l include-aliases
complete -c imdb -l region -r
complete -c imdb -l json
complete -c imdb -l no-header
complete -c imdb -l quiet -s q
complete -c imdb -l aliases
complete -c imdb -l ratings
complete -c imdb -l no-aliases
complete -c imdb -l no-ratings
complete -c imdb -l force
complete -c imdb -l max-age -r
`
	default:
		return errors.New("completion shell must be bash, zsh, or fish")
	}
	_, err := io.WriteString(out, script)
	return err
}

func number(n *int64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatInt(*n, 10)
}

func display(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
