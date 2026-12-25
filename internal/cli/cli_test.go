package cli

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/Ephigenia/imdb-cli/internal/dataset"
	"github.com/Ephigenia/imdb-cli/internal/search"
	"github.com/Ephigenia/imdb-cli/internal/store"
)

// Reordered headers and an extra column exercise name-based schema handling.
const basics = `extra	primaryTitle	tconst	titleType	originalTitle	isAdult	startYear	endYear	runtimeMinutes	genres
x	Spirited Away	tt0245429	movie	千と千尋の神隠し	0	2001	\N	125	Animation,Adventure,Family
x	The Matrix	tt0133093	movie	The Matrix	0	1999	\N	136	Action,Sci-Fi
x	The Matrix Reloaded	tt0234215	movie	The Matrix Reloaded	0	2003	\N	138	Action,Sci-Fi
x	Amélie	tt0211915	movie	Le fabuleux destin d'Amélie Poulain	0	2001	\N	122	Comedy,Romance
x	Amélie Nights	tt1000001	short	Amélie Nights	0	2020	\N	\N	\N
x	A "quoted" title	tt1000002	movie	"Quoted"	0	\N	\N	\N	\N
x	"Starts with a quote	tt1000003	movie	"Starts with a quote	0	1990	\N	90	Drama
x	100%_Real	tt1000004	movie	100%_Real	0	2020	\N	90	Drama
x	The Matrix Secret	tt1000005	movie	The Matrix Secret	1	2024	\N	90	Drama
x	Matrix Unknown	tt1000006	novelType	Matrix Unknown	\N	\N	\N	\N	\N
x	Series Name	tt1000007	tvSeries	Series Name	0	2000	2005	30	Comedy
x	Pilot Episode	tt2000001	tvEpisode	Pilot Episode	0	2001	\N	30	Comedy
x	Second Series	tt3000001	tvSeries	Second Series	0	2001	2003	30	Drama
x	Season Opener	tt3000002	tvEpisode	Season Opener	0	2002	\N	30	Drama
x	Broken numeric	tt1000008	movie	Broken numeric	0	not-a-year	\N	90	Drama
x	Broken adult	tt1000009	movie	Broken adult	2	2000	\N	90	Drama
x	Broken ID	wrong	movie	Broken ID	0	2000	\N	90	Drama
`

const aliases = `titleId	ordering	title	region	language	types	attributes	isOriginalTitle
tt0245429	1	Le Voyage de Chihiro	FR	fr	\N	\N	0
tt0245429	2	Le Voyage de Chihiro	FR	fr	\N	\N	0
tt0245429	3	Chihiro voyage	CA	fr	\N	\N	0
tt0211915	1	Amélie	FR	fr	\N	\N	0
tt0133093	1	Matrice	FR	fr	\N	\N	0
tt0234215	1	Matrice Reloaded	CA	fr	\N	\N	0
tt9999999	1	Orphan	FR	fr	\N	\N	0
`

const ratings = `numVotes	tconst	averageRating
900000	tt0245429	8.6
2000000	tt0133093	8.7
600000	tt0234215	7.2
\N	tt0211915	\N
100	tt1000001	NaN
-1	tt1000002	5.0
20	tt9999999	5.0
`

const episodes = `tconst	parentTconst	seasonNumber	episodeNumber
tt2000001	tt1000007	1	1
tt3000002	tt3000001	2	1
tt9999998	tt1000007	1	2
`

func compressed(t testing.TB, data string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := io.WriteString(w, data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func fixtureSnapshot(t *testing.T, includeOptional bool) string {
	t.Helper()
	cache := t.TempDir()
	path := filepath.Join(cache, store.Filename)
	ctx := context.Background()
	db, err := store.Create(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	datasets := []struct{ name, data string }{
		{"title.basics", basics},
		{"title.episode", episodes},
	}
	if includeOptional {
		datasets = append(datasets,
			struct{ name, data string }{"title.akas", aliases},
			struct{ name, data string }{"title.ratings", ratings},
		)
	}
	status := store.Status{ImportedAt: "2026-01-02T03:04:05Z"}
	for _, d := range datasets {
		archive := filepath.Join(cache, d.name+".gz")
		if err := os.WriteFile(archive, compressed(t, d.data), 0600); err != nil {
			t.Fatal(err)
		}
		stats, err := dataset.Import(ctx, db, archive, d.name, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		status.Datasets = append(status.Datasets, stats)
	}
	if err := store.Finish(ctx, db, status); err != nil {
		t.Fatal(err)
	}
	return cache
}

func run(t *testing.T, cache string, args ...string) (string, string, error) {
	t.Helper()
	var out, stderr bytes.Buffer
	err := RunWithIO(context.Background(), append([]string{"--cache-dir", cache}, args...), strings.NewReader(""), &out, &stderr)
	return out.String(), stderr.String(), err
}

func TestCommandHelp(t *testing.T) {
	cache := t.TempDir()
	for _, args := range [][]string{nil, {"--help"}, {"help"}} {
		out, stderr, err := run(t, cache, args...)
		if err != nil || stderr != "" || !strings.Contains(out, "imdb COMMAND --help") ||
			strings.Contains(out, "Examples:") {
			t.Fatalf("main help %v: %q, stderr %q, err %v", args, out, stderr, err)
		}
	}
	for _, command := range []string{"search", "update", "get", "status", "version", "completion"} {
		t.Run(command, func(t *testing.T) {
			for _, args := range [][]string{{command, "--help"}, {command, "-h"}, {"help", command}} {
				out, stderr, err := run(t, cache, args...)
				if err != nil || stderr != "" || !strings.Contains(out, "Usage: imdb "+command) ||
					!strings.Contains(out, "Examples:") || strings.Contains(out, "Commands:\n") {
					t.Fatalf("help %v: %q, stderr %q, err %v", args, out, stderr, err)
				}
			}
		})
	}
	for _, args := range [][]string{{"search", "query", "--help"}, {"completion", "bash", "--help"}} {
		out, _, err := run(t, cache, args...)
		if err != nil || !strings.Contains(out, "Usage: imdb "+args[0]) {
			t.Fatalf("interspersed help %v: %q, %v", args, out, err)
		}
	}
	if _, _, err := run(t, cache, "help", "unknown"); err == nil {
		t.Fatal("help for an unknown command must fail")
	}
	if _, err := os.Stat(filepath.Join(cache, store.Filename)); !os.IsNotExist(err) {
		t.Fatalf("help must not create a snapshot: %v", err)
	}
}

func TestSearchAndGet(t *testing.T) {
	cache := fixtureSnapshot(t, true)
	tests := []struct {
		name string
		args []string
		ids  []string
	}{
		{"primary Unicode case", []string{"SPIRITED AWAY"}, []string{"tt0245429"}},
		{"original title", []string{"千と千尋"}, []string{"tt0245429"}},
		{"exact ID", []string{"tt0133093"}, []string{"tt0133093"}},
		{"rank before year", []string{"the matrix"}, []string{"tt0133093", "tt0234215"}},
		{"type year genre limit", []string{"matrix", "--year", "1999", "--type", "movie", "--genre", "sci-fi", "--limit", "1"}, []string{"tt0133093"}},
		{"episode parent", []string{"Pilot", "--parent", "tt1000007"}, []string{"tt2000001"}},
		{"parent excludes other titles", []string{"Pilot", "--parent", "tt0133093"}, []string{}},
		{"parent without query", []string{"--parent", "tt1000007"}, []string{"tt2000001"}},
		{"parent without query with filters", []string{"--parent", "tt1000007", "--type", "tvEpisode", "--year", "2001", "--sort", "title"}, []string{"tt2000001"}},
		{"parent without query with aliases", []string{"--parent", "tt1000007", "--include-aliases"}, []string{"tt2000001"}},
		{"parent without query excluded by filter", []string{"--parent", "tt1000007", "--type", "movie"}, []string{}},
		{"parent without matching episodes", []string{"--parent", "tt0133093"}, []string{}},
		{"season filter", []string{"--parent", "tt3000001", "--season", "2"}, []string{"tt3000002"}},
		{"season excludes other seasons", []string{"--parent", "tt3000001", "--season", "1"}, []string{}},
		{"season with query", []string{"Pilot", "--season", "1"}, []string{"tt2000001"}},
		{"season zero matches nothing", []string{"Pilot", "--season", "0"}, []string{}},
		{"aliases deduplicated", []string{"chihiro", "--include-aliases", "--region", "fr"}, []string{"tt0245429"}},
		{"alias region excluded", []string{"reloaded", "--include-aliases", "--region", "FR"}, []string{}},
		{"aliases opt in", []string{"chihiro"}, []string{}},
		{"unicode normalization", []string{"AMÉLIE"}, []string{"tt0211915", "tt1000001"}},
		{"no accent folding", []string{"amelie"}, []string{}},
		{"quotes literal", []string{`"quoted"`}, []string{"tt1000002"}},
		{"leading quote preserved", []string{`"Starts`}, []string{"tt1000003"}},
		{"short query fallback prefers movie", []string{"ÉL"}, []string{"tt0211915", "tt1000001"}},
		{"wildcards literal", []string{"%_"}, []string{"tt1000004"}},
		{"FTS-length punctuation literal", []string{"0%_"}, []string{"tt1000004"}},
		{"FTS operators literal", []string{"matrix OR chihiro"}, []string{}},
		{"SQL literal", []string{`' OR 1=1 --`}, []string{}},
		{"min votes", []string{"matrix", "--min-votes", "1000000"}, []string{"tt0133093"}},
		{"include adult and unknown", []string{"matrix", "--include-adult"}, []string{"tt1000005", "tt0234215", "tt0133093", "tt1000006"}},
		{"open ended type", []string{"matrix", "--type", "novelType", "--include-adult"}, []string{"tt1000006"}},
		{"limit", []string{"matrix", "--limit=1"}, []string{"tt0234215"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"search"}, tt.args...)
			out, stderr, err := run(t, cache, append(args, "--json")...)
			if len(tt.ids) > 0 && err != nil {
				t.Fatalf("%v; stderr: %s", err, stderr)
			}
			if len(tt.ids) == 0 && ExitCode(err) != 1 {
				t.Fatalf("no-match search should exit 1, got %v", err)
			}
			var titles []search.Title
			if err := json.Unmarshal([]byte(out), &titles); err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(titles))
			for _, title := range titles {
				ids = append(ids, title.ID)
			}
			if !reflect.DeepEqual(ids, tt.ids) {
				t.Fatalf("got %v, want %v; output: %s", ids, tt.ids, out)
			}
			if stderr != "" {
				t.Fatalf("unexpected stderr: %s", stderr)
			}
		})
	}

	out, _, err := run(t, cache, "search", "chihiro", "--include-aliases", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var titles []search.Title
	if err := json.Unmarshal([]byte(out), &titles); err != nil {
		t.Fatal(err)
	}
	if len(titles) != 1 || titles[0].MatchedAlias == nil || titles[0].Rating == nil ||
		*titles[0].Rating != 8.6 || titles[0].Votes == nil || *titles[0].Votes != 900000 {
		t.Fatalf("missing alias/rating enrichment: %s", out)
	}
	out, _, err = run(t, cache, "get", "tt1000002", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var title search.Title
	if err := json.Unmarshal([]byte(out), &title); err != nil {
		t.Fatal(err)
	}
	if title.StartYear != nil || title.RuntimeMinutes != nil || title.Rating != nil ||
		title.Votes != nil || title.SeasonNumber != nil || title.EpisodeNumber != nil ||
		len(title.Genres) != 0 || title.Title != `A "quoted" title` ||
		title.URL != "https://www.imdb.com/title/tt1000002/" {
		t.Fatalf("incorrect missing fields/quotes/URL: %s", out)
	}
	out, _, err = run(t, cache, "get", "tt2000001", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &title); err != nil ||
		title.SeasonNumber == nil || *title.SeasonNumber != 1 ||
		title.EpisodeNumber == nil || *title.EpisodeNumber != 1 {
		t.Fatalf("episode numbers missing from get output: %s, %v", out, err)
	}
	out, _, err = run(t, cache, "search", "Pilot", "--parent", "tt1000007",
		"--fields", "id,season_number,episode_number", "--format", "tsv")
	if err != nil || out != "tt2000001\t1\t1\n" {
		t.Fatalf("episode numbers missing from search output: %q, %v", out, err)
	}
	if _, _, err := run(t, cache, "get", "tt1000005"); err != nil {
		t.Fatalf("get must include adult titles: %v", err)
	}
	out, _, err = run(t, cache, "get", "tt1000007")
	if err != nil || !strings.Contains(out, "2000-2005") {
		t.Fatalf("year range output: %q, %v", out, err)
	}
	out, _, err = run(t, cache, "search", "spirited away")
	for _, field := range []string{"tt0245429", "Spirited Away", "2001", "movie", "Animation,Adventure,Family", "8.6", "900000"} {
		if err != nil || !strings.Contains(out, field) {
			t.Fatalf("human output missing %q: %q, %v", field, out, err)
		}
	}
}

func TestPipelineOutputAndFlags(t *testing.T) {
	cache := fixtureSnapshot(t, true)
	out, _, err := run(t, cache, "search", "matrix", "--format", "tsv", "--fields", "id,title", "--no-header")
	if err != nil || out != "tt0234215\tThe Matrix Reloaded\ntt0133093\tThe Matrix\n" {
		t.Fatalf("TSV output = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "matrix", "--format", "jsonl")
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(strings.NewReader(out))
	var count int
	for scanner.Scan() {
		var title search.Title
		if err := json.Unmarshal(scanner.Bytes(), &title); err != nil {
			t.Fatal(err)
		}
		count++
	}
	if err := scanner.Err(); err != nil || count != 2 {
		t.Fatalf("JSONL rows = %d, scanner error = %v", count, err)
	}
	out, _, err = run(t, cache, "search", "matrix", "--format", "id")
	if err != nil || out != "tt0234215\ntt0133093\n" {
		t.Fatalf("ID output = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "The Matrix", "-n1", "-tmovie", "-y1990..2000", "--exact", "--min-rating", "8.7", "--sort", "rating", "--json")
	if err != nil {
		t.Fatalf("combined short flags: %v", err)
	}
	var titles []search.Title
	if err := json.Unmarshal([]byte(out), &titles); err != nil || len(titles) != 1 || titles[0].ID != "tt0133093" {
		t.Fatalf("combined flags output = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "not present")
	if ExitCode(err) != 1 || out != "" {
		t.Fatalf("no results = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "matrix", "--year", "0..0")
	if ExitCode(err) != 1 || out != "" {
		t.Fatalf("zero-year range should filter results: %q, err = %v", out, err)
	}
	if _, _, err := run(t, cache, "search", "matrix", "--fields", "not-a-field"); err == nil {
		t.Fatal("invalid fields should fail even when there are no results")
	}
	out, _, err = run(t, cache, "search", "matrix", "--quiet")
	if err != nil || out != "" {
		t.Fatalf("quiet match = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "no matches", "-q")
	if ExitCode(err) != 1 || out != "" {
		t.Fatalf("quiet miss = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "matrix", "--format", "csv", "--fields", "title,genres")
	if err != nil || !strings.Contains(out, `"Action,Sci-Fi"`) {
		t.Fatalf("CSV fields are not quoted: %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "search", "not present", "--format", "csv")
	if ExitCode(err) != 1 || out != "" {
		t.Fatalf("empty CSV search should not print a header: %q, err = %v", out, err)
	}
}

func TestStdinBatchLookupAndSearch(t *testing.T) {
	cache := fixtureSnapshot(t, true)
	var out, stderr bytes.Buffer
	err := RunWithIO(context.Background(),
		[]string{"--cache-dir", cache, "search", "-", "--format", "tsv", "--fields", "query,id", "--no-header"},
		strings.NewReader("\n matrix \nspirited away\n"), &out, &stderr)
	if err != nil || out.String() != "matrix\ttt0234215\nmatrix\ttt0133093\nspirited away\ttt0245429\n" {
		t.Fatalf("stdin search = %q, stderr %q, err %v", out.String(), stderr.String(), err)
	}
	out.Reset()
	stderr.Reset()
	err = RunWithIO(context.Background(),
		[]string{"--cache-dir", cache, "get", "-", "--format", "id"},
		strings.NewReader("tt0133093\nhttps://www.imdb.com/title/tt0245429/\n"), &out, &stderr)
	if err != nil || out.String() != "tt0133093\ntt0245429\n" {
		t.Fatalf("stdin get = %q, stderr %q, err %v", out.String(), stderr.String(), err)
	}
	out.Reset()
	stderr.Reset()
	err = RunWithIO(context.Background(),
		[]string{"--cache-dir", cache, "get", "tt0133093", "tt9999998", "https://www.imdb.com/title/tt0245429/"},
		strings.NewReader(""), &out, &stderr)
	if ExitCode(err) != 1 || !strings.Contains(out.String(), "tt0133093") || !strings.Contains(out.String(), "tt0245429") ||
		!strings.Contains(stderr.String(), "tt9999998") {
		t.Fatalf("partial get = %q, stderr %q, err %v", out.String(), stderr.String(), err)
	}
}

func TestFiltersCacheAndCompletion(t *testing.T) {
	cache := fixtureSnapshot(t, true)
	out, _, err := run(t, cache, "search", "matrix", "--type", "movie,tvSeries", "--genre", "Comedy", "--genre", "Sci-Fi", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var titles []search.Title
	if err := json.Unmarshal([]byte(out), &titles); err != nil || len(titles) != 2 {
		t.Fatalf("type and OR genre filters = %q, err %v", out, err)
	}
	_, _, err = run(t, cache, "status", "--max-age", "7d")
	if ExitCode(err) != 1 {
		t.Fatalf("stale snapshot exit code = %d, err = %v", ExitCode(err), err)
	}
	if _, _, err := run(t, cache, "status", "--max-age", "10y"); err != nil {
		t.Fatalf("freshness threshold: %v", err)
	}
	stdout := bytes.Buffer{}
	_, _, err = run(t, cache, "status", "--max-age", "7d", "--quiet")
	if ExitCode(err) != 1 {
		t.Fatalf("quiet stale status exit code = %d, err = %v", ExitCode(err), err)
	}
	t.Setenv("IMDB_CACHE_DIR", cache)
	stdout.Reset()
	if err := RunWithIO(context.Background(), []string{"status", "--json"}, strings.NewReader(""), &stdout, io.Discard); err != nil {
		t.Fatalf("IMDB_CACHE_DIR not used: %v", err)
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		stdout.Reset()
		if err := RunWithIO(context.Background(), []string{"completion", shell}, strings.NewReader(""), &stdout, io.Discard); err != nil ||
			!strings.Contains(stdout.String(), "imdb") {
			t.Fatalf("%s completion = %q, err = %v", shell, stdout.String(), err)
		}
	}
}

func TestStatusAndErrors(t *testing.T) {
	cache := fixtureSnapshot(t, true)
	out, _, err := run(t, cache, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var status store.Status
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		t.Fatal(err)
	}
	if status.ImportedAt != "2026-01-02T03:04:05Z" || len(status.Datasets) != 4 ||
		status.Datasets[0].Rows != 14 || status.Datasets[0].Skipped != 3 ||
		status.Datasets[1].Rows != 2 || status.Datasets[1].Skipped != 1 ||
		status.Datasets[2].Rows != 6 || status.Datasets[2].Skipped != 1 ||
		status.Datasets[3].Rows != 4 || status.Datasets[3].Skipped != 3 {
		t.Fatalf("incorrect status: %s", out)
	}
	for _, args := range [][]string{
		{"search"},
		{"search", "--parent="},
		{"search", "--parent", "tt1000007", "--exact"},
		{"search", " ", "--parent", "tt1000007"},
		{"search", "matrix", "--limit", "0"},
		{"search", "matrix", "--limit", "1001"},
		{"search", "matrix", "--year", "-2"},
		{"search", "matrix", "--year", "-1"},
		{"search", "matrix", "--season", "-1"},
		{"search", "matrix", "--min-votes", "-1"},
		{"search", "matrix", "--region", "FR"},
		{"search", " "},
		{"search", "matrix", "--type"},
		{"search", "matrix", "--no-such-option"},
		{"search", "too", "many", "arguments"},
		{"get", "not-an-id"},
		{"get", "tt9999999"},
		{"update", "extra"},
		{"not-a-command"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, _, err := run(t, cache, args...)
			if err == nil || out != "" {
				t.Fatalf("wanted explicit error and empty stdout; got %q, %v", out, err)
			}
		})
	}
	if _, _, err := run(t, cache, "search", "pilot", "--parent", "bad-id"); err == nil ||
		!strings.Contains(err.Error(), "--parent must be an IMDb title ID") {
		t.Fatalf("invalid parent ID should fail explicitly: %v", err)
	}
	noOptional := fixtureSnapshot(t, false)
	for _, flag := range [][]string{{"--include-aliases"}, {"--min-votes", "1"}, {"--min-rating", "0"}} {
		_, _, err := run(t, noOptional, append([]string{"search", "matrix"}, flag...)...)
		if err == nil || !strings.Contains(err.Error(), "not imported") {
			t.Fatalf("missing optional dataset must be explicit: %v", err)
		}
	}
	empty := t.TempDir()
	if _, _, err := run(t, empty, "search", "matrix"); err == nil || !strings.Contains(err.Error(), "update") {
		t.Fatalf("missing snapshot should explain update: %v", err)
	}
	if _, err := os.Stat(filepath.Join(empty, store.Filename)); !os.IsNotExist(err) {
		t.Fatalf("read commands must not create a database: %v", err)
	}
	out, _, err = run(t, cache, "search", "--json", "--", "-nothing")
	if ExitCode(err) != 1 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("dash-prefixed query: %q, %v", out, err)
	}
}

func TestUpdateAtomicityAndValidators(t *testing.T) {
	good := compressed(t, basics)
	episode := compressed(t, episodes)
	aka := compressed(t, aliases)
	rating := compressed(t, ratings)
	lastModified := "Fri, 02 Jan 2026 03:04:05 GMT"
	badHeader := compressed(t, "tconst\tprimaryTitle\ntt1\tBroken\n")
	badWidth := compressed(t, basics+"x\tbroken\n")
	truncated := append([]byte(nil), good[:len(good)-5]...)
	corrupt := append([]byte(nil), good...)
	corrupt[len(corrupt)-8] ^= 0xff
	empty := compressed(t, strings.SplitN(basics, "\n", 2)[0]+"\n")
	mode := ""
	requests := 0
	sawConditional := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing user agent")
		}
		if mode == "http" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if mode == "conditional" {
			if r.Header.Get("If-None-Match") != `"fixture-v1"` || r.Header.Get("If-Modified-Since") != lastModified {
				t.Error("missing conditional request validators")
			}
			sawConditional = true
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if mode == "force" && (r.Header.Get("If-None-Match") != "" || r.Header.Get("If-Modified-Since") != "") {
			t.Error("--force must bypass validators")
		}
		w.Header().Set("ETag", `"fixture-v1"`)
		w.Header().Set("Last-Modified", lastModified)
		data := good
		switch r.URL.Path {
		case "/title.episode.tsv.gz":
			data = episode
		case "/title.akas.tsv.gz":
			data = aka
		case "/title.ratings.tsv.gz":
			data = rating
		}
		switch mode {
		case "header":
			data = badHeader
		case "width":
			data = badWidth
		case "truncated":
			data = truncated
		case "checksum":
			data = corrupt
		case "empty":
			data = empty
		case "short-http":
			w.Header().Set("Content-Length", fmt.Sprint(len(data)+100))
		}
		if _, err := w.Write(data); err != nil {
			t.Errorf("write HTTP response: %v", err)
		}
	}))
	defer server.Close()
	cache := t.TempDir()
	var progress bytes.Buffer
	u := dataset.NewUpdater(cache, &progress)
	u.BaseURL = server.URL
	u.Client = server.Client()
	ctx := context.Background()
	status, err := u.Update(ctx, dataset.UpdateOptions{Aliases: true, Ratings: true})
	if err != nil {
		t.Fatal(err)
	}
	if status.ImportedAt == "" || len(status.Datasets) != 4 || requests != 4 {
		t.Fatalf("bad successful update: %+v, requests: %d", status, requests)
	}
	if !strings.Contains(progress.String(), "skipped 3") {
		t.Fatalf("skip counts not surfaced: %s", progress.String())
	}
	dbPath := filepath.Join(cache, store.Filename)
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range []string{"http", "header", "width", "truncated", "checksum", "empty", "short-http"} {
		t.Run(failure, func(t *testing.T) {
			mode = failure
			if _, err := u.Update(ctx, dataset.UpdateOptions{Force: true}); err == nil {
				t.Fatal("wanted update failure")
			}
			after, err := os.ReadFile(dbPath)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("failed update changed active database: %v", err)
			}
			out, _, err := run(t, cache, "get", "tt0133093", "--json")
			if err != nil || !strings.Contains(out, "The Matrix") {
				t.Fatalf("old snapshot unusable: %q, %v", out, err)
			}
			staging, err := filepath.Glob(filepath.Join(cache, ".snapshot-*"))
			if err != nil || len(staging) != 0 {
				t.Fatalf("staging files leaked: %v, %v", staging, err)
			}
			if _, err := os.Stat(filepath.Join(cache, ".update.lock")); !os.IsNotExist(err) {
				t.Fatalf("lock leaked: %v", err)
			}
		})
	}
	mode = "force"
	oldReader, err := store.Open(ctx, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldReader.Close() }()
	_, updateErr := u.Update(ctx, dataset.UpdateOptions{Force: true})
	if runtime.GOOS == "windows" {
		if updateErr == nil || !strings.Contains(updateErr.Error(), "activate snapshot") {
			t.Fatalf("Windows must reject replacement while a reader is open: %v", updateErr)
		}
	} else if updateErr != nil {
		t.Fatal(updateErr)
	}
	oldStatus, err := store.ReadStatus(ctx, oldReader)
	if err != nil || len(oldStatus.Datasets) != 4 {
		t.Fatalf("existing reader lost its original snapshot: %+v, %v", oldStatus, err)
	}
	if err := oldReader.Close(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if _, err := u.Update(ctx, dataset.UpdateOptions{Force: true}); err != nil {
			t.Fatalf("Windows replacement failed after closing reader: %v", err)
		}
	}
	mode = "conditional"
	if _, err := u.Update(ctx, dataset.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if !sawConditional {
		t.Fatal("did not reuse cached archive")
	}
	db, err := store.Open(ctx, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if db != nil {
			if err := db.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	final, err := store.ReadStatus(ctx, db)
	if err != nil || len(final.Datasets) != 4 {
		t.Fatalf("optional datasets should be retained by default: %+v, %v", final, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = nil
	if _, err := u.Update(ctx, dataset.UpdateOptions{DropAliases: true, DropRatings: true}); err != nil {
		t.Fatal(err)
	}
	db2, err := store.Open(ctx, cache)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db2.Close() }()
	dropped, err := store.ReadStatus(ctx, db2)
	if err != nil || len(dropped.Datasets) != 2 {
		t.Fatalf("explicitly dropped optional datasets remain: %+v, %v", dropped, err)
	}
}

func TestUpdateLockAndCancellation(t *testing.T) {
	cache := t.TempDir()
	if err := os.WriteFile(filepath.Join(cache, ".update.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	u := dataset.NewUpdater(cache, io.Discard)
	if _, err := u.Update(context.Background(), dataset.UpdateOptions{}); err == nil || !strings.Contains(err.Error(), "lock") {
		t.Fatalf("concurrent update should be rejected: %v", err)
	}
	if err := os.Remove(filepath.Join(cache, ".update.lock")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := u.Update(ctx, dataset.UpdateOptions{}); err == nil {
		t.Fatal("cancelled update must fail")
	}
	if _, err := os.Stat(filepath.Join(cache, store.Filename)); !os.IsNotExist(err) {
		t.Fatalf("cancelled update activated database: %v", err)
	}
}

func TestVersion(t *testing.T) {
	oldVersion := version
	version = "1.2.3"
	t.Cleanup(func() { version = oldVersion })

	cache := t.TempDir()
	out, _, err := run(t, cache, "version")
	if err != nil || out != "imdb 1.2.3\n" {
		t.Fatalf("version output = %q, err = %v", out, err)
	}
	out, _, err = run(t, cache, "version", "--json")
	var got struct {
		Version string `json:"version"`
	}
	if err == nil {
		err = json.Unmarshal([]byte(out), &got)
	}
	if err != nil || got.Version != "1.2.3" {
		t.Fatalf("JSON version output = %q, err = %v", out, err)
	}
}

func BenchmarkSearch(b *testing.B) {
	cache := b.TempDir()
	path := filepath.Join(cache, store.Filename)
	ctx := context.Background()
	db, err := store.Create(ctx, path)
	if err != nil {
		b.Fatal(err)
	}

	var data strings.Builder
	data.WriteString("tconst\ttitleType\tprimaryTitle\toriginalTitle\tisAdult\tstartYear\tendYear\truntimeMinutes\tgenres\n")
	for i := 1; i <= 30000; i++ {
		fmt.Fprintf(&data, "tt%07d\tmovie\tSynthetic Matrix Title %d\tOriginal Synthetic Matrix %d\t0\t2000\t\\N\t90\tDrama\n", i, i, i)
	}
	archive := filepath.Join(cache, "basics.tsv.gz")
	if err := os.WriteFile(archive, compressed(b, data.String()), 0600); err != nil {
		b.Fatal(err)
	}
	if _, err := dataset.Import(ctx, db, archive, "title.basics", io.Discard); err != nil {
		b.Fatal(err)
	}
	if err := store.Finish(ctx, db, store.Status{}); err != nil {
		b.Fatal(err)
	}
	if err := db.Close(); err != nil {
		b.Fatal(err)
	}
	db, err = store.Open(ctx, cache)
	if err != nil {
		b.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			b.Error(err)
		}
	}()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Season: -1 is the "unset" sentinel expected by search.Options.
		if _, err := search.Search(ctx, db, store.Capabilities{}, search.Options{Query: "matrix", Limit: 20, Season: -1}); err != nil {
			b.Fatal(err)
		}
	}
}
