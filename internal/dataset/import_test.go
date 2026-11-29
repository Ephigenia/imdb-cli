package dataset

import (
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Ephigenia/imdb-cli/internal/store"
)

func TestImportAcrossTransactionBatches(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "basics.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	if _, err := fmt.Fprintln(z, "tconst\ttitleType\tprimaryTitle\toriginalTitle\tisAdult\tstartYear\tendYear\truntimeMinutes\tgenres"); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 10001; i++ {
		if _, err := fmt.Fprintf(z, "tt%d\tmovie\tTitle %d\tTitle %d\t0\t2001\t\\N\t90\tDrama\n", i, i, i); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := store.Create(ctx, filepath.Join(dir, "staging.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	stats, err := Import(ctx, db, path, "title.basics", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM titles").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if stats.Rows != 10001 || stats.Skipped != 0 || count != 10001 {
		t.Fatalf("batch boundary lost rows: stats=%+v, count=%d", stats, count)
	}
}
