# imdb-cli

A Go CLI for searching a **local snapshot** of IMDb's downloadable title datasets.
It does not call IMDb's live search endpoint. Search, get, and status work offline;
only `update` accesses the network.

## Install

Requires Go 1.24 or newer. SQLite is pure Go (`modernc.org/sqlite`); CGO is not needed.

```sh
go build -o imdb ./cmd/imdb
./imdb update
./imdb search "spirited away" --type movie --limit 10
```

Building requires network access to download Go dependencies initially.
Tagged GitHub releases also provide standalone binaries for Linux, macOS, and
Windows, each for amd64 and arm64. Extract the archive for your platform and
put `imdb` (or `imdb.exe`) on your PATH. Verify downloads against the release's
`checksums.txt`. Windows archives are ZIP; Linux/macOS archives are tar.gz.

## Commands

```sh
imdb version
imdb update --aliases --ratings
imdb search "the matrix" --type movie --year 1999 --limit 10
imdb search "amélie" --region FR --include-aliases
imdb search "matrix" --genre Sci-Fi --min-votes 10000 --json
imdb search "matrix" --include-adult
imdb get tt0133093 --json
imdb status --json
imdb --cache-dir /path/to/cache search "spirited away"
```

`--cache-dir` and `--json` are accepted on every command. Options can precede or
follow the query; quote multi-word queries. Use `--` before a query beginning with
a hyphen. `--help` shows the commands, options, and example searches.

- `update` always imports basics. `--aliases` adds alternate/localized titles and
  `--ratings` adds ratings and vote counts. Each update **replaces the full
  snapshot**; repeat these flags on subsequent updates to keep optional datasets.
- `search` searches primary and original titles and supports exact IMDb IDs.
  `--include-aliases` also searches imported aliases and deduplicates results by
  title ID, returning a deterministic matched alias. `--region` requires
  `--include-aliases`: matching aliases must have that region; primary/original
  matches must have at least one alias in that region.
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
- Results rank exact ID, exact primary title, exact original title, other title
  substrings, then alias-only matches. Ties sort by start year descending, title,
  and ID. `--limit` defaults to 20 and accepts 1–1000.
- Human output includes ID, title, year/range, type, genres, rating, votes, matched
  alias, and URL. Missing ratings/votes/years display as `-`. JSON searches return
  arrays (including `[]` for no matches); `get` returns one object, with explicit
  `null` values for missing numeric fields and matched alias. Errors go to stderr
  with a nonzero exit code.

## Storage and updates

The default cache is `imdb-cli` under Go's `os.UserCacheDir()` (for example
`~/Library/Caches/imdb-cli` on macOS, or `$XDG_CACHE_HOME/imdb-cli` on Linux).
The directory holds compressed downloads, HTTP validators, and `imdb.sqlite`.
Imports stream one TSV row at a time through gzip and use batched transactions.
Headers are mapped by name; extra columns are ignored, missing or duplicate
required headers and incorrect row widths abort the update. IMDb TSV quotes are
preserved literally, not interpreted as CSV quoting. `\N` maps to missing values.
Invalid numeric/UTF-8 rows and aliases/ratings without a matching basic title
are skipped and counted on stderr and in status. An empty basics import fails.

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
are unchanged, `update` rebuilds the requested snapshot from cached archives.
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
