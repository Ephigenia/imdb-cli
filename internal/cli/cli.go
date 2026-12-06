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

func newExitError(code int, silent bool, message string) error {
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

// resolveCacheDir returns the dataset cache directory, honoring
// IMDB_CACHE_DIR before falling back to the user cache directory.
func resolveCacheDir() (string, error) {
	if cache := os.Getenv("IMDB_CACHE_DIR"); cache != "" {
		return cache, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("find user cache directory: %w", err)
	}
	return filepath.Join(cache, "imdb-cli"), nil
}

func RunWithIO(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) error {
	cache, err := resolveCacheDir()
	if err != nil {
		return err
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
	if len(args) == 0 {
		_, err := io.WriteString(out, help)
		return err
	}
	command := args[0]
	switch command {
	case "help":
		return runHelp(out, args[1:])
	case "completion":
		return runCompletion(out, args[1:])
	case "search", "get", "update", "status", "version":
	default:
		return usage(fmt.Errorf("unknown command %q; run imdb help", command))
	}
	p, err := parseCommand(command, cache, args[1:])
	if errors.Is(err, flag.ErrHelp) {
		_, writeErr := io.WriteString(out, commandHelp[command])
		return writeErr
	}
	if err != nil {
		return err
	}
	switch command {
	case "update":
		return runUpdate(ctx, p, out, stderr)
	case "version":
		return runVersion(p, out)
	case "status":
		return runStatus(ctx, p, out)
	case "search":
		return runSearch(ctx, p, in, out)
	default:
		return runGet(ctx, p, in, out, stderr)
	}
}

func runHelp(out io.Writer, args []string) error {
	if len(args) == 0 {
		_, err := io.WriteString(out, help)
		return err
	}
	if len(args) != 1 {
		return usage(errors.New("help expects at most one command"))
	}
	text, ok := commandHelp[args[0]]
	if !ok {
		return usage(fmt.Errorf("unknown command %q; run imdb help", args[0]))
	}
	_, err := io.WriteString(out, text)
	return err
}

func isHelpFlag(arg string) bool { return arg == "--help" || arg == "-h" }

func runCompletion(out io.Writer, args []string) error {
	if (len(args) == 1 && isHelpFlag(args[0])) || (len(args) == 2 && isHelpFlag(args[1])) {
		_, err := io.WriteString(out, commandHelp["completion"])
		return err
	}
	if len(args) != 1 {
		return usage(errors.New("completion expects one shell: bash, zsh, or fish"))
	}
	if err := writeCompletion(out, args[0]); err != nil {
		return usage(err)
	}
	return nil
}

// parsedCommand holds everything parsed and validated from a command
// invocation; the runners consume it without touching flag state again.
type parsedCommand struct {
	fs       *flag.FlagSet
	cache    string
	json     bool
	format   string
	fields   []string // nil when --fields was not given
	noHeader bool
	quiet    bool
	maxAge   string
	options  search.Options
	update   dataset.UpdateOptions
}

// allowedFlags returns the flags each command accepts. All commands share
// one FlagSet so that a misplaced flag yields "not valid for" instead of a
// generic parse error.
func allowedFlags(command string) map[string]bool {
	allowed := map[string]bool{"cache-dir": true, "json": true}
	if command == "search" || command == "get" {
		for _, name := range []string{"format", "fields", "no-header", "quiet", "q"} {
			allowed[name] = true
		}
	}
	switch command {
	case "search":
		for _, name := range []string{
			"type", "t", "year", "y", "genre", "limit", "n", "include-adult",
			"include-aliases", "region", "parent", "season", "min-votes", "min-rating", "sort", "exact",
		} {
			allowed[name] = true
		}
	case "update":
		for _, name := range []string{"aliases", "ratings", "no-aliases", "no-ratings", "force"} {
			allowed[name] = true
		}
	case "status":
		allowed["max-age"] = true
		allowed["quiet"] = true
		allowed["q"] = true
	}
	return allowed
}

func parseCommand(command, cache string, args []string) (*parsedCommand, error) {
	p := &parsedCommand{cache: cache}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	p.fs = fs
	fs.StringVar(&p.cache, "cache-dir", cache, "local dataset cache")
	fs.BoolVar(&p.json, "json", false, "output JSON")
	fs.StringVar(&p.format, "format", "table", "output format: table, tsv, csv, json, jsonl, id")
	fieldsArg := fs.String("fields", "", "comma-separated output fields")
	fs.BoolVar(&p.noHeader, "no-header", false, "omit delimited output headers")
	fs.BoolVar(&p.quiet, "quiet", false, "suppress output; return success only when results exist")
	fs.BoolVar(&p.quiet, "q", false, "suppress output")

	p.options.Year = -1
	var types, genres stringList
	yearArg := fs.String("year", "", "start year or inclusive FROM..TO range")
	fs.StringVar(yearArg, "y", "", "start year or inclusive range")
	limit := 20
	fs.IntVar(&limit, "limit", 20, "maximum results (1-1000)")
	fs.IntVar(&limit, "n", 20, "maximum results (1-1000)")
	fs.Var(&types, "type", "title type; repeat or comma-separate values")
	fs.Var(&types, "t", "title type")
	fs.Var(&genres, "genre", "exact genre; repeat or comma-separate values")
	fs.StringVar(&p.options.ParentTconst, "parent", "", "only titles belonging to this TV series ID")
	fs.IntVar(&p.options.Season, "season", -1, "only episodes with this season number")
	fs.BoolVar(&p.options.IncludeAdult, "include-adult", false, "include adult and unknown-adult titles")
	fs.BoolVar(&p.options.IncludeAliases, "include-aliases", false, "search imported alternate titles")
	fs.StringVar(&p.options.Region, "region", "", "alias region; requires --include-aliases")
	fs.Int64Var(&p.options.MinVotes, "min-votes", 0, "minimum votes; requires imported ratings")
	fs.Float64Var(&p.options.MinRating, "min-rating", 0, "minimum IMDb rating (0-10); requires imported ratings")
	fs.StringVar(&p.options.Sort, "sort", "", "sort by votes, rating, year, or title")
	fs.BoolVar(&p.options.Exact, "exact", false, "match complete titles instead of substrings")
	fs.BoolVar(&p.update.Aliases, "aliases", false, "download and import alternate titles")
	fs.BoolVar(&p.update.Ratings, "ratings", false, "download and import ratings")
	fs.BoolVar(&p.update.DropAliases, "no-aliases", false, "remove aliases from the refreshed snapshot")
	fs.BoolVar(&p.update.DropRatings, "no-ratings", false, "remove ratings from the refreshed snapshot")
	fs.BoolVar(&p.update.Force, "force", false, "download even if the cached archive is unchanged")
	fs.StringVar(&p.maxAge, "max-age", "", "fail if snapshot is older than this duration (e.g. 7d)")
	if err := parseInterspersed(fs, expandShortFlags(fs, args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, err
		}
		return nil, usage(err)
	}
	allowed := allowedFlags(command)
	var invalidFlag string
	fs.Visit(func(f *flag.Flag) {
		if !allowed[f.Name] {
			invalidFlag = f.Name
		}
	})
	if invalidFlag != "" {
		return nil, usage(fmt.Errorf("flag --%s is not valid for %s", invalidFlag, command))
	}
	if p.json {
		if p.format != "table" && p.format != "json" {
			return nil, usage(errors.New("--json cannot be combined with a non-JSON --format"))
		}
		p.format = "json"
	}
	if !validFormat(p.format) {
		return nil, usage(fmt.Errorf("unknown output format %q (choose table, tsv, csv, json, jsonl, or id)", p.format))
	}
	p.fields = parseFields(*fieldsArg)
	if *fieldsArg != "" && len(p.fields) == 0 {
		return nil, usage(errors.New("--fields must contain at least one field"))
	}
	for _, field := range p.fields {
		if !validField(field) {
			return nil, usage(fmt.Errorf("unknown output field %q", field))
		}
	}
	yearSet := false
	seasonSet := false
	maxAgeSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "min-rating" {
			p.options.MinRatingSet = true
		}
		if f.Name == "year" || f.Name == "y" {
			yearSet = true
		}
		if f.Name == "season" {
			seasonSet = true
		}
		if f.Name == "max-age" {
			maxAgeSet = true
		}
	})
	p.options.Limit = limit
	p.options.Types = types
	p.options.Genres = genres
	if yearSet && *yearArg == "" {
		return nil, usage(errors.New("--year must not be empty"))
	}
	if maxAgeSet && p.maxAge == "" {
		return nil, usage(errors.New("--max-age must not be empty"))
	}
	if limit < search.MinLimit || limit > search.MaxLimit {
		return nil, usage(errors.New("--limit must be between 1 and 1000"))
	}
	if p.options.MinVotes < 0 {
		return nil, usage(errors.New("--min-votes must be nonnegative"))
	}
	if seasonSet && p.options.Season < 0 {
		return nil, usage(errors.New("--season must be nonnegative"))
	}
	if math.IsNaN(p.options.MinRating) || math.IsInf(p.options.MinRating, 0) ||
		p.options.MinRating < 0 || p.options.MinRating > 10 {
		return nil, usage(errors.New("--min-rating must be between 0 and 10"))
	}
	if p.options.Region != "" && !p.options.IncludeAliases {
		return nil, usage(errors.New("--region requires --include-aliases"))
	}
	if p.options.Sort != "" && p.options.Sort != "votes" && p.options.Sort != "rating" &&
		p.options.Sort != "year" && p.options.Sort != "title" {
		return nil, usage(errors.New("--sort must be votes, rating, year, or title"))
	}
	if *yearArg != "" {
		if err := parseYear(*yearArg, &p.options); err != nil {
			return nil, usage(err)
		}
	}
	return p, nil
}

func runUpdate(ctx context.Context, p *parsedCommand, out, stderr io.Writer) error {
	if p.fs.NArg() != 0 {
		return usage(errors.New("update does not accept positional arguments"))
	}
	status, err := dataset.NewUpdater(p.cache, stderr).Update(ctx, p.update)
	if err != nil {
		return err
	}
	return writeStatus(out, status, p.json)
}

func runVersion(p *parsedCommand, out io.Writer) error {
	if p.fs.NArg() != 0 {
		return usage(errors.New("version does not accept positional arguments"))
	}
	if p.json {
		return writeJSON(out, struct {
			Version string `json:"version"`
		}{Version: version})
	}
	_, err := fmt.Fprintf(out, "imdb %s\n", version)
	return err
}

func runStatus(ctx context.Context, p *parsedCommand, out io.Writer) error {
	if p.fs.NArg() != 0 {
		return usage(errors.New("status does not accept positional arguments"))
	}
	db, err := store.Open(ctx, p.cache)
	if err != nil {
		return err
	}
	status, readErr := store.ReadStatus(ctx, db)
	closeErr := db.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return err
	}
	if p.maxAge != "" {
		age, err := parseDuration(p.maxAge)
		if err != nil {
			return usage(fmt.Errorf("invalid --max-age: %w", err))
		}
		imported, err := time.Parse(time.RFC3339, status.ImportedAt)
		if err != nil {
			return fmt.Errorf("invalid snapshot import timestamp: %w", err)
		}
		if time.Since(imported) > age {
			if !p.quiet {
				if err := writeStatus(out, status, p.json); err != nil {
					return err
				}
			}
			return newExitError(1, false, fmt.Sprintf("snapshot is older than %s", p.maxAge))
		}
	}
	if p.quiet {
		return nil
	}
	return writeStatus(out, status, p.json)
}

func runSearch(ctx context.Context, p *parsedCommand, in io.Reader, out io.Writer) (retErr error) {
	fs := p.fs
	if fs.NArg() > 1 || (fs.NArg() == 0 && p.options.ParentTconst == "") {
		return usage(errors.New("search expects one query or --parent; quote multi-word queries or use - to read from stdin"))
	}
	if fs.NArg() == 1 && fs.Arg(0) != "-" && strings.TrimSpace(fs.Arg(0)) == "" {
		return usage(errors.New("search query must not be empty"))
	}
	if fs.NArg() == 0 && p.options.Exact {
		return usage(errors.New("--exact requires a search query"))
	}
	db, err := store.Open(ctx, p.cache)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, db.Close()) }()
	batch := fs.Arg(0) == "-"
	var results []search.Title
	if batch {
		queries, readErr := readLines(in)
		if readErr != nil {
			return readErr
		}
		for _, query := range queries {
			found, searchErr := search.Search(ctx, db, withQuery(p.options, query))
			if searchErr != nil {
				return searchErr
			}
			for i := range found {
				found[i].Query = query
			}
			results = append(results, found...)
		}
	} else {
		p.options.Query = fs.Arg(0)
		results, err = search.Search(ctx, db, p.options)
		if err != nil {
			return err
		}
	}
	if len(results) == 0 {
		if p.format == "json" && !p.quiet {
			opts := renderOptions{format: p.format, fields: p.fields, noHeader: p.noHeader}
			if err := writeResults(out, results, opts); err != nil {
				return err
			}
		}
		return newExitError(1, true, "no results")
	}
	if p.quiet {
		return nil
	}
	return writeResults(out, results, renderOptions{format: p.format, fields: p.fields, noHeader: p.noHeader, batch: batch})
}

func runGet(ctx context.Context, p *parsedCommand, in io.Reader, out, stderr io.Writer) (retErr error) {
	fs := p.fs
	// get accepts either a single "-" (read IDs from stdin) or a list of
	// IDs/URLs that must not contain "-".
	readStdin := fs.NArg() == 0 || (fs.NArg() == 1 && fs.Arg(0) == "-")
	if !readStdin {
		for _, arg := range fs.Args() {
			if arg == "-" {
				return usage(errors.New("use '-' as the only get argument when reading IDs from stdin"))
			}
		}
	}
	ids := make([]string, 0)
	if readStdin {
		var err error
		ids, err = readLines(in)
		if err != nil {
			return err
		}
	} else {
		ids = append(ids, fs.Args()...)
	}
	db, err := store.Open(ctx, p.cache)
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
	if len(results) > 0 && !p.quiet {
		// A single direct lookup prints one JSON object instead of an array.
		if p.format == "json" && len(results) == 1 && len(ids) == 1 && len(p.fields) == 0 {
			err = writeJSON(out, results[0])
		} else {
			err = writeResults(out, results, renderOptions{format: p.format, fields: p.fields, noHeader: p.noHeader})
		}
		if err != nil {
			return err
		}
	}
	if missing > 0 || len(results) == 0 {
		return newExitError(1, true, "one or more titles were not found")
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

// maxStdinLineBytes caps a single stdin query or ID line.
const maxStdinLineBytes = 1 << 20

func readLines(in io.Reader) ([]string, error) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), maxStdinLineBytes)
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

// outputField couples a selectable output field name with its accessor.
// This catalog is the single source of truth for --fields validation and
// value extraction; keep its order in sync with the help text field list.
type outputField struct {
	name  string
	value func(search.Title) any
}

var outputFields = []outputField{
	{"query", func(t search.Title) any { return t.Query }},
	{"id", func(t search.Title) any { return t.ID }},
	{"title", func(t search.Title) any { return t.Title }},
	{"original_title", func(t search.Title) any { return t.OriginalTitle }},
	{"year", yearValue},
	{"type", func(t search.Title) any { return t.Type }},
	{"is_adult", func(t search.Title) any { return t.Adult }},
	{"start_year", func(t search.Title) any { return t.StartYear }},
	{"end_year", func(t search.Title) any { return t.EndYear }},
	{"runtime_minutes", func(t search.Title) any { return t.RuntimeMinutes }},
	{"season_number", func(t search.Title) any { return t.SeasonNumber }},
	{"episode_number", func(t search.Title) any { return t.EpisodeNumber }},
	{"genres", func(t search.Title) any { return t.Genres }},
	{"rating", func(t search.Title) any { return t.Rating }},
	{"votes", func(t search.Title) any { return t.Votes }},
	{"matched_alias", func(t search.Title) any { return t.MatchedAlias }},
	{"url", func(t search.Title) any { return t.URL }},
}

var fieldAccessors = func() map[string]func(search.Title) any {
	accessors := make(map[string]func(search.Title) any, len(outputFields))
	for _, field := range outputFields {
		accessors[field.name] = field.value
	}
	return accessors
}()

// yearValue renders start_year, appending "-end_year" for ranges.
func yearValue(t search.Title) any {
	if t.StartYear == nil {
		return nil
	}
	year := formatInt64Ptr(t.StartYear)
	if t.EndYear != nil {
		year += "-" + formatInt64Ptr(t.EndYear)
	}
	return year
}

// defaultFields is the field selection used when --fields is not given.
// Every entry must exist in outputFields; the order is intentional and
// differs from the catalog order.
var defaultFields = []string{
	"id", "title", "year", "season_number", "episode_number", "type",
	"genres", "rating", "votes", "matched_alias", "url",
}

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

// renderOptions controls how writeResults renders titles.
type renderOptions struct {
	format   string
	fields   []string // nil selects defaultFields
	noHeader bool
	batch    bool // prepend the query column for stdin batch searches
}

func writeResults(out io.Writer, titles []search.Title, opts renderOptions) error {
	customFields := len(opts.fields) > 0
	fields := opts.fields
	if !customFields {
		fields = append([]string(nil), defaultFields...)
		if opts.batch {
			fields = append([]string{"query"}, fields...)
		}
	}
	for _, field := range fields {
		if !validField(field) {
			return fmt.Errorf("unknown output field %q", field)
		}
	}
	if opts.format == "id" {
		fields = []string{"id"}
	}
	switch opts.format {
	case "json":
		if customFields {
			return writeJSON(out, fieldRecords(titles, fields))
		}
		return writeJSON(out, titles)
	case "jsonl":
		if customFields {
			return writeJSONLines(out, fieldRecords(titles, fields))
		}
		return writeJSONLines(out, titles)
	case "csv":
		return writeCSV(out, titles, fields, opts.noHeader)
	case "table":
		return writeTable(out, titles, fields, opts.noHeader)
	default: // tsv and id
		return writeTSV(out, titles, fields)
	}
}

func fieldRecords(titles []search.Title, fields []string) []map[string]any {
	records := make([]map[string]any, 0, len(titles))
	for _, title := range titles {
		record := make(map[string]any, len(fields))
		for _, field := range fields {
			record[field] = fieldValue(title, field)
		}
		records = append(records, record)
	}
	return records
}

func writeJSONLines[T any](out io.Writer, values []T) error {
	encoder := json.NewEncoder(out)
	for _, value := range values {
		if err := encoder.Encode(value); err != nil {
			return err
		}
	}
	return nil
}

func writeCSV(out io.Writer, titles []search.Title, fields []string, noHeader bool) error {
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

func writeTable(out io.Writer, titles []search.Title, fields []string, noHeader bool) error {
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

func writeTSV(out io.Writer, titles []search.Title, fields []string) error {
	for _, title := range titles {
		if _, err := fmt.Fprintln(out, strings.Join(fieldStrings(title, fields), "\t")); err != nil {
			return err
		}
	}
	return nil
}

func validField(field string) bool {
	_, ok := fieldAccessors[field]
	return ok
}

func fieldValue(title search.Title, field string) any {
	accessor, ok := fieldAccessors[field]
	if !ok {
		return nil
	}
	return accessor(title)
}

func fieldStrings(title search.Title, fields []string) []string {
	values := make([]string, len(fields))
	for i, field := range fields {
		value := fieldValue(title, field)
		switch v := value.(type) {
		case nil:
			values[i] = "-"
		case string:
			values[i] = stripControlChars(v)
		case []string:
			values[i] = stripControlChars(strings.Join(v, ","))
		case *bool:
			if v != nil {
				values[i] = strconv.FormatBool(*v)
			} else {
				values[i] = "-"
			}
		case *int64:
			values[i] = formatInt64Ptr(v)
		case *float64:
			if v != nil {
				values[i] = strconv.FormatFloat(*v, 'f', 1, 64)
			} else {
				values[i] = "-"
			}
		case *string:
			if v != nil {
				values[i] = stripControlChars(*v)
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

// completionFlag describes one CLI flag for completion-script generation.
// This inventory is the single source for all three shells.
type completionFlag struct {
	long     string
	short    string
	takesArg bool
	choices  []string
}

var completionCommands = []string{"version", "update", "search", "get", "status", "completion"}

var completionFlags = []completionFlag{
	{long: "cache-dir", takesArg: true},
	{long: "format", takesArg: true, choices: []string{"table", "tsv", "csv", "json", "jsonl", "id"}},
	{long: "fields", takesArg: true},
	{long: "json"},
	{long: "no-header"},
	{long: "quiet", short: "q"},
	{long: "type", short: "t", takesArg: true},
	{long: "year", short: "y", takesArg: true},
	{long: "genre", takesArg: true},
	{long: "parent", takesArg: true},
	{long: "season", takesArg: true},
	{long: "min-votes", takesArg: true},
	{long: "min-rating", takesArg: true},
	{long: "sort", takesArg: true, choices: []string{"votes", "rating", "year", "title"}},
	{long: "exact"},
	{long: "include-adult"},
	{long: "include-aliases"},
	{long: "region", takesArg: true},
	{long: "limit", short: "n", takesArg: true},
	{long: "aliases"},
	{long: "ratings"},
	{long: "no-aliases"},
	{long: "no-ratings"},
	{long: "force"},
	{long: "max-age", takesArg: true},
}

func completionFlagWords() string {
	var words []string
	for _, f := range completionFlags {
		words = append(words, "--"+f.long)
		if f.short != "" {
			words = append(words, "-"+f.short)
		}
	}
	return strings.Join(words, " ")
}

func writeCompletion(out io.Writer, shell string) error {
	commands := strings.Join(completionCommands, " ")
	var script string
	switch shell {
	case "bash":
		script = fmt.Sprintf(`_imdb() {
  local cur
  cur="${COMP_WORDS[COMP_CWORD]}"
  COMPREPLY=( $(compgen -W "%s %s" -- "$cur") )
}
complete -F _imdb imdb
`, commands, completionFlagWords())
	case "zsh":
		script = fmt.Sprintf(`#compdef imdb
_arguments '1:command:(%s)' '*:option:(%s)'
`, commands, completionFlagWords())
	case "fish":
		var b strings.Builder
		fmt.Fprintf(&b, "complete -c imdb -f -a '%s'\n", commands)
		for _, f := range completionFlags {
			fmt.Fprintf(&b, "complete -c imdb -l %s", f.long)
			if f.short != "" {
				fmt.Fprintf(&b, " -s %s", f.short)
			}
			if len(f.choices) > 0 {
				fmt.Fprintf(&b, " -x -a '%s'", strings.Join(f.choices, " "))
			} else if f.takesArg {
				b.WriteString(" -r")
			}
			b.WriteByte('\n')
		}
		script = b.String()
	default:
		return errors.New("completion shell must be bash, zsh, or fish")
	}
	_, err := io.WriteString(out, script)
	return err
}

func formatInt64Ptr(n *int64) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatInt(*n, 10)
}

func stripControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
