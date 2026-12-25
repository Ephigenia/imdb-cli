# imdb-cli

[![CI](https://github.com/Ephigenia/imdb-cli/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/Ephigenia/imdb-cli/actions/workflows/ci.yml)

A Go CLI for searching a **local snapshot** of IMDb's downloadable title datasets.
It does not call IMDb's live search endpoint. Search, get, and status work offline;
only `update` accesses the network.

```sh
$ imdb search "spirited away" --type movie
ID         TITLE          YEAR  TYPE   GENRES                      RATING  VOTES  MATCHED ALIAS  URL
tt0245429  Spirited Away  2001  movie  Animation,Adventure,Family  -       -      -              https://www.imdb.com/title/tt0245429/
```

## Install

Requires Go 1.24 or newer. SQLite is pure Go (`modernc.org/sqlite`); CGO is not needed.

```sh
go build -o imdb ./cmd/imdb
./imdb update
./imdb search "spirited away" --type movie --limit 10
```

The first update requires a network connection, can take several minutes, and
may need several GB of disk space. The CLI is MIT-licensed; IMDb's datasets are
downloaded separately and subject to IMDb's personal, non-commercial terms.
Review [Data terms](#data-terms) before use.

Building requires network access to download Go dependencies initially.
Tagged GitHub releases also provide standalone binaries for Linux, macOS, and
Windows, each for amd64 and arm64. Extract the archive for your platform and
put `imdb` (or `imdb.exe`) on your PATH. Verify downloads against the release's
`checksums.txt`. Windows archives are ZIP; Linux/macOS archives are tar.gz.

## Commands

```sh
imdb version
imdb update --aliases --ratings
imdb search "the matrix" --type movie --year 1990..2000 --limit 10
imdb search --parent tt0944947 --limit 1000
imdb search --parent tt0944947 --season 2
imdb search "episode title" --parent tt0944947
imdb search "amélie" --region FR --include-aliases
imdb search "matrix" --genre Sci-Fi --min-rating 7.5 --format json
imdb search "matrix" --include-adult
imdb get tt0133093 --json
imdb status --max-age 7d
imdb --cache-dir /path/to/cache search "spirited away"
```

`--cache-dir` and `--json` are accepted on every command except `completion`.
`IMDB_CACHE_DIR` sets the default cache location and is overridden by
`--cache-dir`. Options can precede or follow a search query; quote multi-word
queries. Use `--` before a query beginning with a hyphen. Use `imdb --help` for
the command list and `imdb COMMAND --help` or `imdb help COMMAND` for
command-specific details.

- `update` always imports basics and episode-to-series relationships.
  `--aliases` adds alternate/localized titles and `--ratings` adds ratings and
  vote counts. If the current snapshot already has either optional dataset,
  updates retain and refresh it by default. Use `--no-aliases` or `--no-ratings`
  to drop an optional dataset explicitly. Updates still replace the full snapshot
  atomically.
- `search` searches primary and original titles and supports exact IMDb IDs.
  Omit the query with `--parent` to list episodes for a series, subject to the
  usual result limit and adult-title filter. `--exact` requires a query.
  `--include-aliases` also searches imported aliases and deduplicates results by
  title ID, returning a deterministic matched alias. `--region` requires
  `--include-aliases`: matching aliases must have that region; primary/original
  matches must have at least one alias in that region.
- `--year` accepts one start year or an inclusive range such as `1990..1999`.
  Repeat or comma-separate `--type` values. Repeat `--genre` to match any of the
  requested genres. `--min-rating` and `--min-votes` require imported ratings.
  `--parent` filters to episodes belonging to the specified TV series IMDb
  ID, for example `--parent tt0944947`. `--season` filters to episodes with
  the given season number, for example `--parent tt0944947 --season 2`.
  `--exact` matches a complete primary/original title (or alias when enabled),
  rather than a substring. `--sort` accepts `votes`, `rating`, `year`, or `title`.
  Short forms include `-n` for `--limit`, `-t` for `--type`, and `-y` for
  `--year`; attached values such as `-n10` are supported.
- Searches are **literal, case-insensitive substrings**, normalized with Go's
  Unicode lowercasing. There is no accent folding: `amelie` does not match `Amélie`.
  Quotes, `%`, `_`, and FTS operators are literal text, not query syntax.
  SQLite FTS5 trigram indexes accelerate queries of three or more Unicode
  characters; shorter queries scan and may be slow on the full catalog.
- Adult titles and titles with unknown adult status are excluded by default.
  `--include-adult` includes both. Exact `get` lookups include them.
- `--type` uses IMDb's exact, open-ended type values, such as `movie` or `tvSeries`.
  `--year` matches the start year; `--genre` matches one complete genre without
  regard to ASCII case. `--min-votes` requires imported ratings.
- By default, results rank exact ID, exact primary title, exact original title,
  other title substrings, then alias-only matches. With no `--type` filter,
  movies are preferred within the same relevance rank. Ties sort by start year
  descending, title, and ID; `--sort` replaces this order. `--limit` defaults
  to 20 and accepts 1–1000.
- Human output includes ID, title, year/range, season and episode numbers (for
  episodes), type, genres, rating, votes, matched alias, and URL. Missing values
  display as `-`. JSON searches return arrays (including `[]` for no matches); a
  single-ID JSON `get` returns one object, while multi-ID `get` returns an array.
  JSON retains explicit `null` values for missing numeric fields and matched
  alias. Errors go to stderr with a nonzero exit code.
- `--format` accepts `table` (default), `tsv`, `csv`, `json`, `jsonl`, and `id`.
  `--json` is shorthand for `--format json`. Use
  `--fields id,title,year,rating` to select and order output columns; fields
  include `query`, `id`, `title`, `original_title`, `year`, `type`, `is_adult`,
  `start_year`, `end_year`, `runtime_minutes`, `season_number`, `episode_number`,
  `genres`, `rating`, `votes`,
  `matched_alias`, and `url`. `--no-header` omits table/TSV/CSV headers.
  `--quiet` (or `-q`) suppresses output while retaining the result exit status.
- `search -` reads one query per nonempty stdin line and combines the results.
  Default batch output includes each originating query; use `--fields query,id`
  to include it in custom delimited output. `get` accepts multiple IDs or IMDb
  title URLs; `get -` (or `get` with no arguments) reads them from stdin.
  Missing IDs are reported on stderr while other matches are still printed.
- Exit status is `0` when results are found, `1` when a search has no matches,
  a requested title is missing, or `status --max-age` finds a stale snapshot,
  and `2` for usage or other errors. This supports shell conditionals and
  pipelines, for example:

  ```sh
  imdb search - --format tsv --fields query,id,title < queries.txt
  imdb search "star wars" --format id | xargs imdb get --format jsonl
  imdb search matrix --format tsv --fields votes,title --no-header | sort -nr
  imdb search dune --quiet && echo "Found a match"
  ```

`status --max-age 7d` exits with status 1 when the local snapshot is older than
the requested age. Durations accept Go-style units plus days (`d`), weeks (`w`),
and 365-day years (`y`), for example `24h`, `7d`, or `2w`.

Generate shell completion scripts with `imdb completion bash`, `imdb completion
zsh`, or `imdb completion fish`; follow each shell's standard instructions for
loading or saving the generated script.

## Storage and updates

The default cache is `imdb-cli` under Go's `os.UserCacheDir()` (for example
`~/Library/Caches/imdb-cli` on macOS, or `$XDG_CACHE_HOME/imdb-cli` on Linux).
The directory holds compressed downloads, HTTP validators, and `imdb.sqlite`.
Imports stream one TSV row at a time through gzip and use batched transactions.
Headers are mapped by name; extra columns are ignored, missing or duplicate
required headers and incorrect row widths abort the update. IMDb TSV quotes are
preserved literally, not interpreted as CSV quoting. `\N` maps to missing values.
Invalid numeric/UTF-8 rows and aliases/ratings/episode relationships without a
matching basic title are skipped and counted on stderr and in status. An empty
basics import fails.

Downloads use temporary files, HTTP status/length checks, timeouts, a user agent,
and conditional requests when ETag/Last-Modified validators are available.
`--force` bypasses validators to replace a damaged cached archive. Archives and
the database can be large: allow several GB of space, more with aliases, and
room for the old database and staging database during refresh. Initial imports
and index creation can take substantial time; progress goes to stderr.

Updates build a separate database, close and sync it, then atomically rename it
over the active database. Failed downloads, malformed files, cancellation, or
indexing failures leave the last good database available. Concurrent updates are
blocked by `.update.lock`; after an ungraceful termination, remove that file only
after confirming no updater is running. Readers use read-only snapshot handles.
On macOS/Linux, existing readers can continue using their original snapshot
during replacement. On Windows, close other `imdb` commands before updating:
SQLite readers prevent replacement of an open database. A blocked replacement
fails explicitly, leaves the previous snapshot available, and can be retried
after readers close.

`status` records the successful local import time (UTC), imported datasets, row
counts, and skipped-row counts. IMDb refreshes its source files daily, but local
results only change after a successful explicit `update`. Even when downloads
are unchanged, `update` rebuilds the requested snapshot from cached archives and
preserves optional datasets in the current snapshot unless explicitly dropped.
No cast, crew, people, or episode-relationship enrichment is included.

## Data terms

IMDb provides these data subsets for **personal and non-commercial use**, subject
to its terms. This is not a general-purpose live API, and fields may be missing
or differ from IMDb.com. No IMDb data is bundled with this project.
Review the official documentation, licensing information, and Conditions of Use
before use or distribution; obtain appropriate licensing for commercial use:

- [IMDb Non-Commercial Datasets and schema](https://developer.imdb.com/non-commercial-datasets/)
- [IMDb dataset downloads](https://datasets.imdbws.com/)
- [IMDb non-commercial licensing](https://help.imdb.com/article/imdb/general-information/can-i-use-imdb-data-in-my-software/G5JTRESSHJBBHTGX)
- [IMDb Conditions of Use](https://www.imdb.com/conditions/)

## Development

```sh
make help
make build
make test
make lint
make workflow-lint
make vuln
make check
make benchmark
make coverage
make run ARGS='search "spirited away" --json'
```

The Makefile requires Make and a POSIX shell; on Windows, use a compatible
environment or run the underlying Go commands (`go test ./...`, `go vet ./...`,
`go build ./cmd/imdb`) directly. `lint` checks gofmt formatting, go vet, and
golangci-lint (staticcheck, errcheck, gosec, and errorlint). `workflow-lint`
requires actionlint; `vuln` runs govulncheck and requires Go 1.26 or newer
(the project itself supports Go 1.24 and newer). `check` also runs race-enabled
tests and builds without CGO. `benchmark` reports indexed-search timings on a
generated 30,000-title dataset; timings are informational, not pass/fail thresholds.
`make fmt` formats sources, `make tidy` updates module files, and `make clean`
removes generated binaries, coverage output, and release packages.

The `version` command reports the build version (or JSON with `--json`). Local
builds default to `dev`; `make build VERSION=1.2.3` embeds the supplied value.

Tests use small generated gzip fixtures and a local HTTP server; they do not
download IMDb's production datasets.

### CI and releases

GitHub Actions runs golangci-lint, actionlint, zizmor, govulncheck, and checks
module tidiness. Tests run on Linux, macOS, and Windows; Linux tests exercise
both Go 1.24 (the minimum) and the latest stable Go release, including the race
detector. CI also cross-builds all six supported OS/architecture combinations.
A weekly scheduled (and manually runnable) integration check imports the current
IMDb basics dataset and verifies known lookups. It downloads IMDb's public
dataset, can take several minutes, and is separate from pull-request checks.

Pushing a version tag such as `v0.1.0` runs CI first, then GoReleaser builds all
six OS/architecture combinations with the latest stable Go toolchain. Each
archive contains the binary and this README, including the dataset usage terms.
GoReleaser creates SHA-256 checksums and a draft GitHub release; GitHub Actions
attests the release assets' build provenance before publishing. Tags containing
a hyphen, such as `v0.1.0-rc.1`, are marked as prereleases. Publishing uses the
repository's `GITHUB_TOKEN`; no separate release token is needed.

To build a single release archive locally with Make (requires `tar`, or `zip`
for Windows):

```sh
make dist VERSION=v0.1.0 GOOS=linux GOARCH=amd64
```

Archives are written under `dist/`. Dependabot checks Go modules and pinned
GitHub Actions weekly, grouping updates by ecosystem. GoReleaser release
configuration is in `.goreleaser.yaml`.
