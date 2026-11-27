# Contributing to imdb-cli

For bugs, open an issue with the output of `imdb version`, your OS, the command
you ran, and what you expected to happen. For feature ideas, describe the use
case. Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).

## Submitting changes

1. Use Go 1.24 or newer. See the [development guide](README.md#development)
   for build and lint commands.
2. Keep pull requests focused. Add or update tests for behavior changes, using
   small generated fixtures rather than including IMDb datasets.
3. Run `make fmt` and `make test` before opening a pull request. If you do not
   have Make, run `gofmt -w cmd internal` and `go test ./...`.
4. Explain what changed, why, and how you tested it. Update the README if
   user-facing behavior changes.

Please follow the [Code of Conduct](CODE_OF_CONDUCT.md).
