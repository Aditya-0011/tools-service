//go:build integration

package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type savedPattern struct {
	id        *int32
	title     *string
	pattern   *string
	delimiter *string
	hasHeader *bool
	trim      *bool
	updatedAt *time.Time
	code      int16
}

func savePattern(t *testing.T, pool *pgxpool.Pool, id, userID int32, title, pattern, delimiter string, hasHeader, trim bool) savedPattern {
	t.Helper()
	var p savedPattern
	err := pool.QueryRow(context.Background(),
		`select patternId, patternTitle, patternText, patternDelimiter, patternHasHeader, patternTrim, patternUpdatedAt, outcode from tools.save_pattern($1, $2, $3, $4, $5, $6, $7)`,
		id, userID, title, pattern, delimiter, hasHeader, trim,
	).Scan(&p.id, &p.title, &p.pattern, &p.delimiter, &p.hasHeader, &p.trim, &p.updatedAt, &p.code)
	if err != nil {
		t.Fatalf("save_pattern(%d, %q): %v", id, title, err)
	}
	return p
}

func mustSavePattern(t *testing.T, pool *pgxpool.Pool, id, userID int32, title, pattern, delimiter string) savedPattern {
	t.Helper()
	p := savePattern(t, pool, id, userID, title, pattern, delimiter, false, false)
	if p.code != -1 || p.id == nil {
		t.Fatalf("save_pattern(%d, %q): got %d, want -1", id, title, p.code)
	}
	return p
}

func TestPatternCreateUpdateDelete(t *testing.T) {
	pool := setup(t)

	created := savePattern(t, pool, 0, 1, "Insert rows", "$ONCE\nINSERT INTO t VALUES\n$EACH\n('$0'),", ",", true, false)
	if created.code != -1 || created.id == nil {
		t.Fatalf("create: %d", created.code)
	}
	if *created.title != "Insert rows" || *created.delimiter != "," || !*created.hasHeader || *created.trim || created.updatedAt == nil {
		t.Fatalf("created %+v", created)
	}

	time.Sleep(5 * time.Millisecond)
	updated := savePattern(t, pool, *created.id, 1, "Insert", "$1", ";", false, true)
	if updated.code != -1 || *updated.id != *created.id {
		t.Fatalf("update: %d", updated.code)
	}
	if *updated.title != "Insert" || *updated.pattern != "$1" || *updated.delimiter != ";" || *updated.hasHeader || !*updated.trim {
		t.Fatalf("updated %+v", updated)
	}
	if !updated.updatedAt.After(*created.updatedAt) {
		t.Fatalf("updatedAt %v not after %v", updated.updatedAt, created.updatedAt)
	}

	if p := savePattern(t, pool, 9999, 1, "x", "$0", ",", false, false); p.code != 1 || p.id != nil {
		t.Fatalf("update missing: %d", p.code)
	}

	if code := outcode(t, pool, `select outcode from tools.delete_pattern($1, 1)`, *created.id); code != -1 {
		t.Fatalf("delete: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_pattern($1, 1)`, *created.id); code != 1 {
		t.Fatalf("delete again: %d", code)
	}
	if n := count(t, pool, `select count(*) from tools.pattern`); n != 0 {
		t.Fatalf("stored %d patterns", n)
	}
}

func TestPatternStoredVerbatim(t *testing.T) {
	pool := setup(t)
	body := "  \t('$0', '$1'),\n  "
	for _, delimiter := range []string{"\t", " ", " | ", "12345678", "€€€€€€€€"} {
		p := mustSavePattern(t, pool, 0, 1, "d"+fmt.Sprint(len(delimiter))+delimiter, body, delimiter)
		var gotPattern, gotDelimiter string
		if err := pool.QueryRow(context.Background(),
			`select pattern, delimiter from tools.pattern where id = $1`, *p.id,
		).Scan(&gotPattern, &gotDelimiter); err != nil {
			t.Fatal(err)
		}
		if gotPattern != body || gotDelimiter != delimiter || *p.pattern != body || *p.delimiter != delimiter {
			t.Fatalf("delimiter %q: stored %q / %q", delimiter, gotDelimiter, gotPattern)
		}
	}
}

func TestPatternValidation(t *testing.T) {
	pool := setup(t)
	id := *mustSavePattern(t, pool, 0, 1, "ok", "$0", ",").id

	tests := []struct {
		name      string
		id        int32
		title     string
		pattern   string
		delimiter string
	}{
		{"empty title", 0, "", "$0", ","},
		{"blank title", 0, " \t ", "$0", ","},
		{"long title", 0, strings.Repeat("t", 101), "$0", ","},
		{"empty pattern", 0, "t", "", ","},
		{"oversized pattern", 0, "t", strings.Repeat("é", 10001), ","},
		{"empty delimiter", 0, "t", "$0", ""},
		{"long delimiter", 0, "t", "$0", "123456789"},
		{"negative id", -1, "t", "$0", ","},
		{"update blank title", id, "  ", "$0", ","},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if p := savePattern(t, pool, tt.id, 1, tt.title, tt.pattern, tt.delimiter, false, false); p.code != 4 {
				t.Fatalf("got %d, want 4", p.code)
			}
		})
	}
	if p := savePattern(t, pool, 0, 1, strings.Repeat("t", 100), strings.Repeat("x", 20000), ",", false, false); p.code != -1 {
		t.Fatalf("limits inclusive: %d", p.code)
	}
	if code := outcode(t, pool, `select outcode from tools.save_pattern(0, 1, 'n', null, ',', false, false)`); code != 4 {
		t.Fatalf("null pattern: %d", code)
	}
}

func TestPatternTitleIsUniqueIgnoringCase(t *testing.T) {
	pool := setup(t)
	first := *mustSavePattern(t, pool, 0, 1, "Insert", "$0", ",").id
	second := *mustSavePattern(t, pool, 0, 1, "Update", "$0", ",").id

	if p := savePattern(t, pool, 0, 1, "INSERT", "$1", ",", false, false); p.code != 0 || p.id != nil {
		t.Fatalf("duplicate create: %d", p.code)
	}
	if p := savePattern(t, pool, second, 1, "insert", "$1", ",", false, false); p.code != 0 || p.id != nil {
		t.Fatalf("duplicate rename: %d", p.code)
	}
	if p := savePattern(t, pool, first, 1, "INSERT", "$2", ",", false, false); p.code != -1 || *p.title != "INSERT" {
		t.Fatalf("case-only rename of itself: %d", p.code)
	}
	mustSavePattern(t, pool, 0, 2, "insert", "$0", ",")
	if n := count(t, pool, `select count(*) from tools.pattern where userId = 1`); n != 2 {
		t.Fatalf("stored %d patterns", n)
	}
}

func TestPatternLimitUnderConcurrentCreates(t *testing.T) {
	pool := setup(t)
	if _, err := pool.Exec(context.Background(),
		`insert into tools.pattern (userId, title, pattern, delimiter) select 1, 'seed ' || g, '$0', ',' from generate_series(1, 198) g`,
	); err != nil {
		t.Fatal(err)
	}
	results := parallel(10, func(i int) int16 {
		var code int16
		_ = pool.QueryRow(context.Background(),
			`select outcode from tools.save_pattern(0, 1, $1, '$0', ',', false, false)`, fmt.Sprintf("parallel %d", i),
		).Scan(&code)
		return code
	})
	if results[-1] != 2 || results[6] != 8 {
		t.Fatalf("results %v, want 2 created and 8 over the limit", results)
	}
	if n := count(t, pool, `select count(*) from tools.pattern where userId = 1`); n != 200 {
		t.Fatalf("stored %d patterns", n)
	}
	first := count(t, pool, `select min(id) from tools.pattern where userId = 1`)
	if p := savePattern(t, pool, int32(first), 1, "renamed at limit", "$1", ",", false, false); p.code != -1 {
		t.Fatalf("update at limit: %d", p.code)
	}
	mustSavePattern(t, pool, 0, 2, "other user", "$0", ",")
}

func TestPatternUsersAreIsolated(t *testing.T) {
	pool := setup(t)
	id := *mustSavePattern(t, pool, 0, 1, "Mine", "$0", ",").id

	if p := savePattern(t, pool, id, 2, "Stolen", "$9", ",", false, false); p.code != 1 {
		t.Fatalf("update other user's pattern: %d", p.code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_pattern($1, 2)`, id); code != 1 {
		t.Fatalf("delete other user's pattern: %d", code)
	}
	var title, pattern string
	if err := pool.QueryRow(context.Background(), `select title, pattern from tools.pattern where id = $1`, id).Scan(&title, &pattern); err != nil {
		t.Fatal(err)
	}
	if title != "Mine" || pattern != "$0" {
		t.Fatalf("pattern changed to %q / %q", title, pattern)
	}
}

func TestServiceRoleCannotWritePatterns(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local role tools_service`); err != nil {
		t.Fatal(err)
	}
	var (
		id   *int32
		code int16
	)
	if err := tx.QueryRow(ctx, `select patternId, outcode from tools.save_pattern(0, 1, 'via role', '$0', ',', false, false)`).Scan(&id, &code); err != nil || code != -1 || id == nil {
		t.Fatalf("save_pattern as tools_service: code %d err %v", code, err)
	}
	var n int
	if err := tx.QueryRow(ctx, `select count(*) from tools.pattern where userId = 1`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("select as tools_service: %d %v", n, err)
	}
	if err := tx.QueryRow(ctx, `select outcode from tools.delete_pattern($1, 1)`, *id).Scan(&code); err != nil || code != -1 {
		t.Fatalf("delete_pattern as tools_service: code %d err %v", code, err)
	}
	for _, stmt := range []string{
		`insert into tools.pattern (userId, title, pattern, delimiter) values (1, 'direct', '$0', ',')`,
		`update tools.pattern set title = 'direct'`,
		`delete from tools.pattern`,
	} {
		if _, err := tx.Exec(ctx, `savepoint s`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, stmt); err == nil {
			t.Fatalf("tools_service could run %q", stmt)
		}
		if _, err := tx.Exec(ctx, `rollback to savepoint s`); err != nil {
			t.Fatal(err)
		}
	}
}
