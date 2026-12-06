// Package imdbid validates IMDb title identifiers shared by the importer,
// the search layer, and the CLI.
package imdbid

// Valid reports whether id is an IMDb title ID: "tt" followed by digits.
func Valid(id string) bool {
	if len(id) <= 2 || id[0] != 't' || id[1] != 't' {
		return false
	}
	for _, c := range id[2:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
