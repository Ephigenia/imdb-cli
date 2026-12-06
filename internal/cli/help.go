package cli

const help = `Usage: imdb [--cache-dir DIR] COMMAND [OPTIONS]

Search a local IMDb dataset snapshot. Run imdb update to download it.

Commands:
  update      Download and refresh the local snapshot
  search      Search titles
  random      Pick random titles
  get         Look up titles by IMDb ID or URL
  status      Show snapshot age and dataset counts
  version     Show the build version
  completion  Generate shell completion

Run imdb COMMAND --help or imdb help COMMAND for command details.
Set the cache with --cache-dir or IMDB_CACHE_DIR. IMDb data is for personal,
non-commercial use; see README for terms.
`

const filterHelp = `  -t, --type TYPE       Filter by IMDb title type; repeat or comma-separate
  --parent SERIES_ID    Filter to episodes of the specified IMDb series ID
  -y, --year YEAR       Filter by start year or inclusive FROM..TO range
  --genre GENRE         Match any requested genre; repeat or comma-separate
  --min-votes N         Minimum votes; requires imdb update --ratings
  --min-rating N        Minimum rating (0-10); requires imported ratings
  --include-adult       Include adult and unknown-adult titles
  --include-aliases     Use imported aliases; requires imdb update --aliases
  --region REGION       Filter by alias region; requires --include-aliases
`

const outputHelp = `Output options:
  --format FORMAT       table (default), tsv, csv, json, jsonl, or id
  --json                Shortcut for --format json
  --fields FIELD,...    Select and order output fields
  --no-header           Omit table/CSV headers
  -q, --quiet           Suppress output; preserve result exit status
  --cache-dir DIR       Use a different local cache

Fields: query, id, title, original_title, year, type, is_adult, start_year,
end_year, runtime_minutes, season_number, episode_number, genres, rating, votes,
matched_alias, url. Missing numbers are null in JSON and "-" in text output.
`

var commandHelp = map[string]string{
	"search": `Usage: imdb search [QUERY] [OPTIONS]

Search primary and original titles or an exact IMDb ID in the local snapshot.
Queries are literal, case-insensitive substrings; there is no accent folding.
Use --exact for whole titles. Use - to read one query per nonempty stdin line.
Omit QUERY with --parent to list episodes of a series.
No results exit with status 1; errors exit with status 2.

Filters:
` + filterHelp + `  --exact               Match whole titles or aliases
  --sort ORDER          votes, rating, year, or title (default: relevance)
  -n, --limit N         Maximum results per query (default 20, range 1-1000)

` + outputHelp + `
Examples:
  imdb search "the matrix" --type movie --year 1990..2000
  imdb search --parent tt0944947 --limit 1000
  imdb search "episode title" --parent tt0944947 --json
  imdb search "amélie" --include-aliases --region FR
  imdb search - --format jsonl < queries.txt
  imdb search matrix --format id | xargs imdb get
`,
	"random": `Usage: imdb random [OPTIONS]

Pick random titles from the local snapshot using the filters below.
No results exit with status 1; errors exit with status 2. Sorting and exact
matching are not supported. --include-aliases requires --region with random.

Filters:
` + filterHelp + `  -n, --limit N         Number of results (default 1, range 1-1000)

` + outputHelp + `
Examples:
  imdb random --type movie --genre Horror
  imdb random --parent tt0944947 --limit 5 --format json
  imdb random --min-rating 7 --min-votes 1000
`,
	"get": `Usage: imdb get [ID|URL ...] [OPTIONS]

Look up IMDb title IDs or title URLs in the local snapshot, including adult
titles. With no arguments or a single -, read one ID or URL per stdin line.
Missing titles are reported on stderr; other matches are still printed.
Missing titles or no results exit with status 1; errors exit with status 2.

` + outputHelp + `
Examples:
  imdb get tt0133093 --json
  imdb get tt0133093 https://www.imdb.com/title/tt0245429/
  printf '%s\n' tt0133093 tt0245429 | imdb get - --format jsonl
`,
	"update": `Usage: imdb update [OPTIONS]

Download IMDb datasets and atomically replace the local snapshot. Basics and
episode-to-series relationships are always imported. Previously imported
optional datasets are refreshed unless explicitly dropped. Only update uses
the network; initial downloads and imports may take substantial time and disk.
Failed updates leave the previous snapshot available.

Options:
  --aliases         Import alternate/localized titles
  --ratings         Import ratings and vote counts
  --no-aliases      Drop aliases from the refreshed snapshot
  --no-ratings      Drop ratings from the refreshed snapshot
  --force           Download again without using cached HTTP validators
  --json            Output import status as JSON
  --cache-dir DIR   Use a different local cache

Examples:
  imdb update
  imdb update --aliases --ratings
  imdb update --no-aliases --force
`,
	"status": `Usage: imdb status [OPTIONS]

Show when the local snapshot was imported, with dataset row and skipped counts.
This command works offline. --max-age exits with status 1 for a stale snapshot;
errors exit with status 2.

Options:
  --max-age DURATION   Fail if the snapshot is older than this duration
  --json               Output status as JSON
  -q, --quiet          Suppress output; preserve freshness exit status
  --cache-dir DIR      Use a different local cache

Durations accept Go units and d, w, or y (365 days), such as 24h, 7d, or 2w.

Examples:
  imdb status
  imdb status --json
  imdb status --max-age 7d --quiet
`,
	"version": `Usage: imdb version [OPTIONS]

Show the CLI build version without accessing the local snapshot or network.

Options:
  --json          Output the version as JSON
  --cache-dir DIR Set the local cache location

Examples:
  imdb version
  imdb version --json
`,
	"completion": `Usage: imdb completion SHELL

Print a shell completion script for bash, zsh, or fish. Load or save the script
using your shell's standard instructions. This command works offline.

Examples:
  imdb completion bash
  imdb completion zsh
  imdb completion fish
`,
}
