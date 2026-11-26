//go:build integration

package db

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func listUserIDs(t *testing.T, pool *pgxpool.Pool) []int32 {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select userId from tools.list_user_ids()`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func seedUser(t *testing.T, pool *pgxpool.Pool, userID int32) {
	t.Helper()
	mustCreate(t, pool, userID, "", "root", "a")
	mustCreate(t, pool, userID, "docs/sub", "nested", "b")
	if code := outcode(t, pool, `select outcode from tools.set_note_quota($1, 50, 2097152)`, userID); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	mustSavePattern(t, pool, 0, userID, "Insert", "$0", ",")
}

func userRows(t *testing.T, pool *pgxpool.Pool, userID int32) map[string]int {
	t.Helper()
	return map[string]int{
		"note":       count(t, pool, `select count(*) from tools.note where userId = $1`, userID),
		"note_quota": count(t, pool, `select count(*) from tools.note_quota where userId = $1`, userID),
		"pattern":    count(t, pool, `select count(*) from tools.pattern where userId = $1`, userID),
	}
}

func TestDeleteUserData(t *testing.T) {
	pool := setup(t)

	if ids := listUserIDs(t, pool); len(ids) != 0 {
		t.Fatalf("empty schema lists %v", ids)
	}

	seedUser(t, pool, 10)
	seedUser(t, pool, 11)
	mustSavePattern(t, pool, 0, 12, "Only pattern", "$0", ",")
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(13, 5, 1048576)`); code != -1 {
		t.Fatalf("quota only: %d", code)
	}

	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{10, 11, 12, 13}) {
		t.Fatalf("before purge %v", ids)
	}

	before := userRows(t, pool, 11)

	if code := outcode(t, pool, `select outcode from tools.delete_user_data(10)`); code != -1 {
		t.Fatalf("purge: %d", code)
	}
	for table, n := range userRows(t, pool, 10) {
		if n != 0 {
			t.Errorf("%s still has %d rows for user 10", table, n)
		}
	}
	if after := userRows(t, pool, 11); !maps.Equal(after, before) {
		t.Fatalf("user 11 changed: before %v after %v", before, after)
	}
	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{11, 12, 13}) {
		t.Fatalf("after purge %v", ids)
	}

	if code := outcode(t, pool, `select outcode from tools.delete_user_data(10)`); code != -1 {
		t.Fatalf("purge again: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_user_data(999)`); code != -1 {
		t.Fatalf("purge unknown user: %d", code)
	}

	for _, id := range []int32{12, 13} {
		if code := outcode(t, pool, `select outcode from tools.delete_user_data($1)`, id); code != -1 {
			t.Fatalf("purge %d: %d", id, code)
		}
	}
	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{11}) {
		t.Fatalf("after orphan purge %v", ids)
	}

	mustCreate(t, pool, 10, "", "root", "fresh")
	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{10, 11}) {
		t.Fatalf("after recreate %v", ids)
	}
}

func TestDeleteUserDataWaitsForNoteWriters(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 10, "", "root", "a")

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var code int16
	if err := tx.QueryRow(ctx, `select outcode from tools.create_note(10, '', 'pending', 'b')`).Scan(&code); err != nil || code != -1 {
		t.Fatalf("create in tx: %d %v", code, err)
	}

	done := make(chan int16, 1)
	go func() {
		var c int16
		_ = pool.QueryRow(ctx, `select outcode from tools.delete_user_data(10)`).Scan(&c)
		done <- c
	}()

	select {
	case c := <-done:
		t.Fatalf("purge finished while a note writer held the lock: %d", c)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if c := <-done; c != -1 {
		t.Fatalf("purge: %d", c)
	}
	if n := count(t, pool, `select count(*) from tools.note where userId = 10`); n != 0 {
		t.Fatalf("notes left: %d", n)
	}
}
