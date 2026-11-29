package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/Ephigenia/imdb-cli/internal/dataset"
	"github.com/Ephigenia/imdb-cli/internal/search"
	"github.com/Ephigenia/imdb-cli/internal/store"
)

const help = `Usage: imdb [--cache-dir DIR] COMMAND [OPTIONS]

Commands:
  version             Show the build version
  update              Download basics and atomically replace the local snapshot
                      --aliases --ratings: include optional datasets
                      --force: ignore cached HTTP validators
  search QUERY        Case-insensitive literal substring search (no accent folding)
                      --type TYPE --year YEAR --genre GENRE --limit N (default 20, max 1000)
                      --include-adult --include-aliases --region REGION --min-votes N
  get tt0133093       Look up an exact title ID, including adult titles
  status              Show the last successful import date and dataset counts

Search examples:
  imdb search "spirited away"
  imdb search tt0133093
  imdb search "the matrix" --type movie --year 1999 --limit 5
  imdb search "le voyage de chihiro" --include-aliases --region FR
  imdb search matrix --genre Sci-Fi --min-votes 10000 --json

For the alias and vote-count examples, first run imdb update --aliases --ratings.

All commands accept --cache-dir DIR and --json. Flags may follow the query.
Searches use a local Unicode-lowercased trigram index; queries shorter than three
characters scan the snapshot. No search command downloads data.
Adult and unknown-adult titles are excluded from search unless --include-adult.
--region requires --include-aliases and filters aliases by region.
update replaces the entire snapshot: repeat --aliases/--ratings to retain them.
IMDb data is for personal, non-commercial use; see README for terms.
`

var version = "dev"

func Run(ctx context.Context, args []string, out, stderr io.Writer) (retErr error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return fmt.Errorf("find user cache directory: %w", err)
	}
	cache = filepath.Join(cache, "imdb-cli")
	global := flag.NewFlagSet("imdb", flag.ContinueOnError)
	global.SetOutput(stderr)
	global.StringVar(&cache, "cache-dir", cache, "local dataset cache")
	global.Usage = func() { _, _ = fmt.Fprint(stderr, help) }
	if err := global.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	args = global.Args()
	if len(args) == 0 || args[0] == "help" {
		_, err := fmt.Fprint(out, help)
		return err
	}
	command := args[0]
	if command != "search" && command != "get" && command != "update" && command != "status" && command != "version" {
		return fmt.Errorf("unknown command %q; run imdb help", command)
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, help)
		_, _ = fmt.Fprintf(stderr, "\n%s options:\n", command)
		fs.PrintDefaults()
	}
	fs.StringVar(&cache, "cache-dir", cache, "local dataset cache")
	jsonOutput := fs.Bool("json", false, "output JSON")
	var options search.Options
	var update dataset.UpdateOptions
	switch command {
	case "search":
		fs.StringVar(&options.Type, "type", "", "title type (IMDb value)")
		fs.IntVar(&options.Year, "year", -1, "start year")
		fs.StringVar(&options.Genre, "genre", "", "exact genre")
		fs.IntVar(&options.Limit, "limit", 20, "maximum results (1-1000)")
		fs.BoolVar(&options.IncludeAdult, "include-adult", false, "include adult and unknown-adult titles")
		fs.BoolVar(&options.IncludeAliases, "include-aliases", false, "search imported alternate titles")
		fs.StringVar(&options.Region, "region", "", "alias region; requires --include-aliases")
		fs.Int64Var(&options.MinVotes, "min-votes", 0, "minimum votes; requires imported ratings")
	case "update":
		fs.BoolVar(&update.Aliases, "aliases", false, "download and import alternate titles")
		fs.BoolVar(&update.Ratings, "ratings", false, "download and import ratings")
		fs.BoolVar(&update.Force, "force", false, "download even if the cached archive is unchanged")
	}
	if err := parseInterspersed(fs, args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	want := 0
	if command == "search" || command == "get" {
		want = 1
	}
	if fs.NArg() != want {
		return fmt.Errorf("%s expects %d argument(s); quote multi-word queries; run imdb %s --help", command, want, command)
	}
	var invalidYear bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "year" && options.Year < 0 {
			invalidYear = true
		}
	})
	if invalidYear {
		return errors.New("--year must be nonnegative")
	}
	if command == "update" {
		updater := dataset.NewUpdater(cache, stderr)
		status, err := updater.Update(ctx, update)
		if err != nil {
			return err
		}
		return writeStatus(out, status, *jsonOutput)
	}
	if command == "version" {
		if *jsonOutput {
			return writeJSON(out, struct {
				Version string `json:"version"`
			}{Version: version})
		}
		_, err := fmt.Fprintf(out, "imdb %s\n", version)
		return err
	}
	db, err := store.Open(ctx, cache)
	if err != nil {
		return err
	}
	defer func() {
		retErr = errors.Join(retErr, db.Close())
	}()
	switch command {
	case "status":
		status, err := store.ReadStatus(ctx, db)
		if err != nil {
			return err
		}
		return writeStatus(out, status, *jsonOutput)
	case "get":
		title, err := search.Get(ctx, db, fs.Arg(0))
		if err != nil {
			return err
		}
		if *jsonOutput {
			return writeJSON(out, title)
		}
		return writeTitles(out, []search.Title{title})
	default:
		options.Query = fs.Arg(0)
		titles, err := search.Search(ctx, db, options)
		if err != nil {
			return err
		}
		if *jsonOutput {
			return writeJSON(out, titles)
		}
		return writeTitles(out, titles)
	}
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

func writeTitles(out io.Writer, titles []search.Title) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "ID\tTITLE\tYEAR\tTYPE\tGENRES\tRATING\tVOTES\tMATCHED ALIAS\tURL"); err != nil {
		return err
	}
	for _, t := range titles {
		year := number(t.StartYear)
		if t.EndYear != nil {
			year += "-" + number(t.EndYear)
		}
		rating := "-"
		if t.Rating != nil {
			rating = strconv.FormatFloat(*t.Rating, 'f', 1, 64)
		}
		alias := "-"
		if t.MatchedAlias != nil {
			alias = display(*t.MatchedAlias)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			t.ID, display(t.Title), year, display(t.Type), display(strings.Join(t.Genres, ",")),
			rating, number(t.Votes), alias, t.URL); err != nil {
			return err
		}
	}
	return w.Flush()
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
