package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A search is logged once per person per 10 minutes, and junk isn't logged.
func TestLogSearch(t *testing.T) {
	pool := testDB(t)
	repo := NewAnalyticsRepository(pool)
	ctx := context.Background()
	searcher := "a:test-" + GetIdToRecord("S")
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM search_logs WHERE searcher = $1`, searcher); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	count := func() (n int, kinds int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT count(*), count(kind) FROM search_logs WHERE searcher = $1`, searcher).Scan(&n, &kinds); err != nil {
			t.Fatal(err)
		}
		return n, kinds
	}

	for _, q := range []string{"Saffron  Rice", "saffron rice", " SAFFRON RICE "} {
		if err := repo.LogSearch(ctx, "", searcher, q, "", "food", 0); err != nil {
			t.Fatalf("log %q: %v", q, err)
		}
	}
	if n, _ := count(); n != 1 {
		t.Errorf("the same search 3 times = %d rows, want 1", n)
	}
	if err := repo.LogSearch(ctx, "", searcher, "dates", "", "weapons", 0); err != nil {
		t.Fatal(err)
	}
	if n, kinds := count(); n != 2 || kinds != 1 {
		t.Errorf("unknown kind: rows %d, tagged %d (want 2, 1)", n, kinds)
	}
	for name, err := range map[string]error{
		"too long":       repo.LogSearch(ctx, "", searcher, strings.Repeat("a", 101), "", "", 0),
		"negative count": repo.LogSearch(ctx, "", searcher, "tea", "", "", -1),
		"no searcher":    repo.LogSearch(ctx, "", "", "tea", "", "", 0),
	} {
		if !errors.Is(err, ErrBadSearchLog) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if n, _ := count(); n != 2 {
		t.Errorf("junk was logged: %d rows", n)
	}
}
