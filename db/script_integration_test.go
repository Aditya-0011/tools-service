//go:build integration

package db

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setup(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TOOLS_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("TOOLS_TEST_POSTGRES_URL is not set")
	}
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 32
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	if _, err := pool.Exec(ctx, `drop schema if exists tools cascade`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"master", "note", "pattern"} {
		script, err := os.ReadFile("../sql/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("loading %s.sql: %v", name, err)
		}
	}
	return pool
}

func outcode(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int16 {
	t.Helper()
	var code int16
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&code); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return code
}

func create(t *testing.T, pool *pgxpool.Pool, userID int32, folder, title, content string) (int32, int16) {
	t.Helper()
	var id *int32
	var code int16
	err := pool.QueryRow(context.Background(),
		`select noteId, outcode from tools.create_note($1, $2, $3, $4)`, userID, folder, title, content,
	).Scan(&id, &code)
	if err != nil {
		t.Fatalf("create_note(%s/%s): %v", folder, title, err)
	}
	if id == nil {
		return 0, code
	}
	return *id, code
}

func mustCreate(t *testing.T, pool *pgxpool.Pool, userID int32, folder, title, content string) int32 {
	t.Helper()
	id, code := create(t, pool, userID, folder, title, content)
	if code != -1 {
		t.Fatalf("create_note(%s/%s): got %d, want -1", folder, title, code)
	}
	return id
}

type lockResult struct {
	acquired bool
	holder   *string
	lockedAt *time.Time
	expires  *time.Time
	version  *int32
	code     int16
}

func lock(t *testing.T, pool *pgxpool.Pool, id, userID int32, editor uuid.UUID, takeOver bool) lockResult {
	t.Helper()
	var r lockResult
	err := pool.QueryRow(context.Background(),
		`select acquired, holderId::text, holderLockedAt, holderExpiresAt, noteVersion, outcode from tools.lock_note($1, $2, $3, 'tab', $4)`,
		id, userID, editor.String(), takeOver,
	).Scan(&r.acquired, &r.holder, &r.lockedAt, &r.expires, &r.version, &r.code)
	if err != nil {
		t.Fatalf("lock_note: %v", err)
	}
	return r
}

func save(t *testing.T, pool *pgxpool.Pool, id, userID int32, editor uuid.UUID, version int32, content string) (int16, *int32) {
	t.Helper()
	var code int16
	var newVersion *int32
	err := pool.QueryRow(context.Background(),
		`select outcode, noteVersion from tools.save_note($1, $2, $3, $4, $5)`, id, userID, editor.String(), version, content,
	).Scan(&code, &newVersion)
	if err != nil {
		t.Fatalf("save_note: %v", err)
	}
	return code, newVersion
}

func expire(t *testing.T, pool *pgxpool.Pool, id int32) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`update tools.note set lockExpiresAt = now() - interval '1 second' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func parallel(n int, fn func(i int) int16) map[int16]int {
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results = map[int16]int{}
	)
	for i := range n {
		wg.Go(func() {
			code := fn(i)
			mu.Lock()
			results[code]++
			mu.Unlock()
		})
	}
	wg.Wait()
	return results
}

func TestDefaultQuota(t *testing.T) {
	pool := setup(t)
	var maxNotes, maxBytes int32
	if err := pool.QueryRow(context.Background(), `select maxNotes, maxBytes from tools.note_limits(1)`).Scan(&maxNotes, &maxBytes); err != nil {
		t.Fatal(err)
	}
	if maxNotes != 500 || maxBytes != 52428800 {
		t.Fatalf("defaults: %d notes, %d bytes", maxNotes, maxBytes)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 0, 1048576)`); code != 4 {
		t.Fatalf("invalid quota: got %d, want 4", code)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 7, 2097152)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 8, 3145728)`); code != -1 {
		t.Fatalf("update quota: %d", code)
	}
	if err := pool.QueryRow(context.Background(), `select maxNotes, maxBytes from tools.note_limits(1)`).Scan(&maxNotes, &maxBytes); err != nil {
		t.Fatal(err)
	}
	if maxNotes != 8 || maxBytes != 3145728 {
		t.Fatalf("upserted: %d notes, %d bytes", maxNotes, maxBytes)
	}
}

func TestNoteLimitUnderConcurrentCreates(t *testing.T) {
	pool := setup(t)
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 5, 52428800)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	results := parallel(20, func(i int) int16 {
		var code int16
		_ = pool.QueryRow(context.Background(),
			`select outcode from tools.create_note(1, '', $1, 'x')`, "note "+string(rune('a'+i)),
		).Scan(&code)
		return code
	})
	if results[-1] != 5 || results[6] != 15 {
		t.Fatalf("results %v, want 5 created and 15 over the limit", results)
	}
	if n := count(t, pool, `select count(*) from tools.note where userId = 1`); n != 5 {
		t.Fatalf("stored %d notes", n)
	}
	if _, code := create(t, pool, 2, "", "other user", "x"); code != -1 {
		t.Fatalf("other user: %d", code)
	}
}

func TestStorageLimitUnderConcurrentCreates(t *testing.T) {
	pool := setup(t)
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 100, 1048576)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	body := strings.Repeat("a", 300000)
	results := parallel(10, func(i int) int16 {
		var code int16
		_ = pool.QueryRow(context.Background(),
			`select outcode from tools.create_note(1, 'big', $1, $2)`, "note "+string(rune('a'+i)), body,
		).Scan(&code)
		return code
	})
	if results[-1] != 3 || results[7] != 7 {
		t.Fatalf("results %v, want 3 created and 7 over the limit", results)
	}
	if n := count(t, pool, `select coalesce(sum(size), 0)::int from tools.note where userId = 1`); n != 900000 {
		t.Fatalf("stored %d bytes", n)
	}
}

func TestStorageLimitUnderConcurrentSaves(t *testing.T) {
	pool := setup(t)
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 100, 1048576)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	ids := make([]int32, 4)
	editors := make([]uuid.UUID, 4)
	for i := range ids {
		ids[i] = mustCreate(t, pool, 1, "", "note "+string(rune('a'+i)), "")
		editors[i] = uuid.NewV7()
		if r := lock(t, pool, ids[i], 1, editors[i], false); !r.acquired {
			t.Fatal("lock not acquired")
		}
	}
	body := strings.Repeat("b", 400000)
	results := parallel(4, func(i int) int16 {
		var code int16
		_ = pool.QueryRow(context.Background(),
			`select outcode from tools.save_note($1, 1, $2, 1, $3)`, ids[i], editors[i].String(), body,
		).Scan(&code)
		return code
	})
	if results[-1] != 2 || results[7] != 2 {
		t.Fatalf("results %v, want 2 saved and 2 over the limit", results)
	}
}

func TestSizeIsBytes(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "unicode", "héllo")
	if n := count(t, pool, `select size from tools.note where id = $1`, id); n != 6 {
		t.Fatalf("size %d, want 6", n)
	}
	if _, code := create(t, pool, 1, "", "too big", strings.Repeat("x", 1048577)); code != 4 {
		t.Fatalf("oversized note: got %d, want 4", code)
	}
}

func TestTitleIsUniqueIgnoringCase(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 1, "Docs", "Readme", "")
	if _, code := create(t, pool, 1, "docs", "README", ""); code != 0 {
		t.Fatalf("duplicate: got %d, want 0", code)
	}
	mustCreate(t, pool, 1, "Docs/sub", "Readme", "")
	mustCreate(t, pool, 2, "Docs", "Readme", "")
	other := mustCreate(t, pool, 1, "Docs", "Other", "")
	var code int16
	if err := pool.QueryRow(context.Background(),
		`select outcode from tools.rename_note($1, 1, 'DOCS', 'readme', null)`, other).Scan(&code); err != nil {
		t.Fatal(err)
	}
	if code != 0 {
		t.Fatalf("rename into a clash: got %d, want 0", code)
	}
	if err := pool.QueryRow(context.Background(),
		`select outcode from tools.rename_note($1, 1, 'Docs', 'OTHER', null)`, other).Scan(&code); err != nil {
		t.Fatal(err)
	}
	if code != -1 {
		t.Fatalf("case-only rename: got %d, want -1", code)
	}
}

func TestPathValidation(t *testing.T) {
	pool := setup(t)
	cases := []struct {
		folder, title string
		want          int16
	}{
		{"", "root note", -1},
		{"a/b/c/d/e/f/g/h/i/j", "deep", -1},
		{"a/b/c/d/e/f/g/h/i/j/k", "too deep", 4},
		{"a/../b", "dots", 4},
		{"./a", "dot", 4},
		{"a//b", "empty segment", 4},
		{"/a", "leading slash", 4},
		{"a/", "trailing slash", 4},
		{" a", "padded", 4},
		{strings.Repeat("x", 65), "long segment", 4},
		{"a", "with/slash", 4},
		{"a", "with\\backslash", 4},
		{"a", "tab\tchar", 4},
		{"a", "   ", 4},
	}
	for _, c := range cases {
		if _, code := create(t, pool, 1, c.folder, c.title, ""); code != c.want {
			t.Errorf("create(%q, %q): got %d, want %d", c.folder, c.title, code, c.want)
		}
	}
}

func TestLockAcquireRenewTakeOverExpiry(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "locked", "v1")
	a, b := uuid.NewV7(), uuid.NewV7()

	first := lock(t, pool, id, 1, a, false)
	if !first.acquired || first.holder == nil || *first.holder != a.String() || *first.version != 1 {
		t.Fatalf("first lock: %+v", first)
	}
	if !first.expires.After(time.Now().Add(100 * time.Second)) {
		t.Fatalf("lease too short: %v", first.expires)
	}

	time.Sleep(20 * time.Millisecond)
	renewed := lock(t, pool, id, 1, a, false)
	if !renewed.acquired || !renewed.lockedAt.Equal(*first.lockedAt) || !renewed.expires.After(*first.expires) {
		t.Fatalf("renew: %+v (first %+v)", renewed, first)
	}

	blocked := lock(t, pool, id, 1, b, false)
	if blocked.acquired || blocked.holder == nil || *blocked.holder != a.String() || blocked.code != -1 {
		t.Fatalf("blocked lock: %+v", blocked)
	}

	taken := lock(t, pool, id, 1, b, true)
	if !taken.acquired || *taken.holder != b.String() || taken.lockedAt.Equal(*first.lockedAt) {
		t.Fatalf("take over: %+v", taken)
	}
	if code, _ := save(t, pool, id, 1, a, 1, "stale tab"); code != 3 {
		t.Fatalf("save after take over: got %d, want 3", code)
	}

	expire(t, pool, id)
	back := lock(t, pool, id, 1, a, false)
	if !back.acquired || *back.holder != a.String() {
		t.Fatalf("lock after expiry: %+v", back)
	}

	if r := lock(t, pool, id, 2, a, false); r.code != 1 {
		t.Fatalf("other user's note: got %d, want 1", r.code)
	}
	if r := lock(t, pool, id, 1, uuid.NewV4(), true); r.acquired || r.code != 4 {
		t.Fatalf("v4 editor: %+v, want code 4", r)
	}
}

func TestLockSerializesConcurrentEditors(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "contended", "")
	results := parallel(10, func(int) int16 {
		var acquired bool
		if err := pool.QueryRow(context.Background(),
			`select acquired from tools.lock_note($1, 1, $2, 'tab', false)`, id, uuid.NewV7().String(),
		).Scan(&acquired); err != nil {
			return 2
		}
		if acquired {
			return 1
		}
		return 0
	})
	if results[1] != 1 || results[0] != 9 {
		t.Fatalf("results %v, want exactly one editor to acquire", results)
	}
}

func TestSaveChecks(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "draft", "v1")
	a, b := uuid.NewV7(), uuid.NewV7()

	if code, _ := save(t, pool, id, 1, a, 1, "no lock"); code != 3 {
		t.Fatalf("save without lock: got %d, want 3", code)
	}
	lock(t, pool, id, 1, a, false)
	if code, _ := save(t, pool, id, 1, b, 1, "wrong editor"); code != 3 {
		t.Fatalf("save by another editor: got %d, want 3", code)
	}
	if code, _ := save(t, pool, id, 1, a, 2, "stale"); code != 5 {
		t.Fatalf("stale version: got %d, want 5", code)
	}
	if code, _ := save(t, pool, 999, 1, a, 1, "missing"); code != 1 {
		t.Fatalf("missing note: got %d, want 1", code)
	}
	if code, _ := save(t, pool, id, 2, a, 1, "other user"); code != 1 {
		t.Fatalf("other user: got %d, want 1", code)
	}

	expire(t, pool, id)
	if code, _ := save(t, pool, id, 1, a, 1, "expired"); code != 3 {
		t.Fatalf("expired lease: got %d, want 3", code)
	}

	lock(t, pool, id, 1, a, false)
	code, version := save(t, pool, id, 1, a, 1, "v2 content")
	if code != -1 || version == nil || *version != 2 {
		t.Fatalf("save: code %d version %v", code, version)
	}
	var content string
	var size int
	var expires time.Time
	if err := pool.QueryRow(context.Background(),
		`select content, size, lockExpiresAt from tools.note where id = $1`, id).Scan(&content, &size, &expires); err != nil {
		t.Fatal(err)
	}
	if content != "v2 content" || size != 10 || !expires.After(time.Now().Add(100*time.Second)) {
		t.Fatalf("stored %q size %d expires %v", content, size, expires)
	}
	if code, _ := save(t, pool, id, 1, a, 1, "stale again"); code != 5 {
		t.Fatalf("old version after save: got %d, want 5", code)
	}

	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 10, 1048576)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	mustCreate(t, pool, 1, "", "filler", strings.Repeat("f", 1000000))
	if code, _ := save(t, pool, id, 1, a, 2, strings.Repeat("g", 60000)); code != 7 {
		t.Fatalf("growing past the storage limit: got %d, want 7", code)
	}
	if code, _ := save(t, pool, id, 1, a, 2, "tiny"); code != -1 {
		t.Fatalf("shrinking: got %d, want -1", code)
	}
}

func TestRenameAndDeleteRespectLiveLock(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "shared", "")
	holder, other := uuid.NewV7(), uuid.NewV7()
	lock(t, pool, id, 1, holder, false)

	if code := outcode(t, pool, `select outcode from tools.rename_note($1, 1, '', 'renamed', null)`, id); code != 3 {
		t.Fatalf("rename without editor: got %d, want 3", code)
	}
	if code := outcode(t, pool, `select outcode from tools.rename_note($1, 1, '', 'renamed', $2)`, id, other.String()); code != 3 {
		t.Fatalf("rename by another editor: got %d, want 3", code)
	}
	if code := outcode(t, pool, `select outcode from tools.rename_note($1, 1, 'moved', 'renamed', $2)`, id, holder.String()); code != -1 {
		t.Fatalf("rename by holder: got %d, want -1", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_note($1, 1, $2)`, id, other.String()); code != 3 {
		t.Fatalf("delete by another editor: got %d, want 3", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_note($1, 2, null)`, id); code != 1 {
		t.Fatalf("delete by another user: got %d, want 1", code)
	}
	expire(t, pool, id)
	if code := outcode(t, pool, `select outcode from tools.delete_note($1, 1, null)`, id); code != -1 {
		t.Fatalf("delete after expiry: got %d, want -1", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_note($1, 1, null)`, id); code != 1 {
		t.Fatalf("second delete: got %d, want 1", code)
	}
}

func TestReleaseIsIdempotent(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 1, "", "release", "")
	a, b := uuid.NewV7(), uuid.NewV7()
	lock(t, pool, id, 1, a, false)

	if code := outcode(t, pool, `select outcode from tools.release_note($1, 1, $2)`, id, b.String()); code != -1 {
		t.Fatalf("release by another editor: %d", code)
	}
	if n := count(t, pool, `select count(*) from tools.note where id = $1 and lockEditorId is not null`, id); n != 1 {
		t.Fatal("another editor released the lock")
	}
	for range 2 {
		if code := outcode(t, pool, `select outcode from tools.release_note($1, 1, $2)`, id, a.String()); code != -1 {
			t.Fatalf("release: %d", code)
		}
	}
	if n := count(t, pool, `select count(*) from tools.note where id = $1 and lockEditorId is null and lockExpiresAt is null`, id); n != 1 {
		t.Fatal("lock was not cleared")
	}
	if code := outcode(t, pool, `select outcode from tools.release_note(999, 1, $1)`, a.String()); code != 1 {
		t.Fatalf("missing note: got %d, want 1", code)
	}
}

func move(t *testing.T, pool *pgxpool.Pool, userID int32, from, to string) (int16, string) {
	t.Helper()
	var code int16
	var folder, title *string
	err := pool.QueryRow(context.Background(),
		`select outcode, clashFolder, clashTitle from tools.move_folder($1, $2, $3)`, userID, from, to,
	).Scan(&code, &folder, &title)
	if err != nil {
		t.Fatalf("move_folder: %v", err)
	}
	if folder == nil || title == nil {
		return code, ""
	}
	return code, *folder + "|" + *title
}

func folders(t *testing.T, pool *pgxpool.Pool, userID int32) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`select folder || '|' || title from tools.note where userId = $1 order by lower(folder), lower(title)`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

func TestMoveFolder(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 1, "a", "One", "")
	mustCreate(t, pool, 1, "a/b", "Two", "")
	mustCreate(t, pool, 1, "a_c", "Sibling", "")
	mustCreate(t, pool, 1, "ab", "Prefix", "")
	mustCreate(t, pool, 1, "z", "one", "")
	mustCreate(t, pool, 2, "a", "Untouched", "")

	if code, _ := move(t, pool, 1, "a", "a"); code != 8 {
		t.Fatalf("into itself: got %d, want 8", code)
	}
	if code, _ := move(t, pool, 1, "a", "A/b"); code != 8 {
		t.Fatalf("into a subfolder: got %d, want 8", code)
	}
	if code, _ := move(t, pool, 1, "missing", "x"); code != 1 {
		t.Fatalf("missing folder: got %d, want 1", code)
	}
	if code, _ := move(t, pool, 1, "a/../b", "x"); code != 4 {
		t.Fatalf("invalid folder: got %d, want 4", code)
	}
	code, clash := move(t, pool, 1, "a", "Z")
	if code != 0 || clash != "z|one" {
		t.Fatalf("collision: got %d %q, want 0 \"z|one\"", code, clash)
	}

	if code, _ := move(t, pool, 1, "a", "x/y"); code != -1 {
		t.Fatalf("move: got %d, want -1", code)
	}
	want := []string{"a_c|Sibling", "ab|Prefix", "x/y/b|Two", "x/y|One", "z|one"}
	if got := folders(t, pool, 1); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after move: %v, want %v", got, want)
	}
	if got := folders(t, pool, 2); len(got) != 1 || got[0] != "a|Untouched" {
		t.Fatalf("other user changed: %v", got)
	}

	if code, _ := move(t, pool, 1, "X/Y", "q"); code != -1 {
		t.Fatalf("case-insensitive move: got %d", code)
	}
	if code, _ := move(t, pool, 1, "q", "Q"); code != -1 {
		t.Fatalf("case-only rename: got %d", code)
	}
	if code, _ := move(t, pool, 1, "Q/b", ""); code != -1 {
		t.Fatalf("move to root: got %d", code)
	}
	want = []string{"Q|One", "a_c|Sibling", "ab|Prefix", "z|one", "|Two"}
	if got := folders(t, pool, 1); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after renames: %v, want %v", got, want)
	}
}

func TestMoveFolderIntoAncestor(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 10, "a/b/c", "t", "")
	mustCreate(t, pool, 10, "a/b/b/c", "t", "")

	if code, _ := move(t, pool, 10, "a/b", "a"); code != -1 {
		t.Fatalf("move into ancestor: got %d, want -1", code)
	}
	want := []string{"a/b/c|t", "a/c|t"}
	if got := folders(t, pool, 10); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("after move: %v, want %v", got, want)
	}
}

func TestMoveFolderLimits(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 1, "a/b/c/d/e/f/g/h/i", "deep", "")
	mustCreate(t, pool, 1, "x/y", "shallow", "")
	if code, _ := move(t, pool, 1, "x", "a/b/c/d/e/f/g/h/i/j"); code != 9 {
		t.Fatalf("too deep: got %d, want 9", code)
	}
	if code, _ := move(t, pool, 1, "a", strings.Repeat("l", 64)+"/"+strings.Repeat("m", 64)+"/"+strings.Repeat("n", 64)+"/"+strings.Repeat("o", 50)); code != 9 {
		t.Fatalf("too long: got %d, want 9", code)
	}
	if got := folders(t, pool, 1); len(got) != 2 || got[0] != "a/b/c/d/e/f/g/h/i|deep" {
		t.Fatalf("rejected move changed rows: %v", got)
	}
}

func TestDeleteFolder(t *testing.T) {
	pool := setup(t)
	mustCreate(t, pool, 1, "trash", "one", "")
	locked := mustCreate(t, pool, 1, "trash/sub", "two", "")
	mustCreate(t, pool, 1, "trash2", "keep", "")
	lock(t, pool, locked, 1, uuid.NewV7(), false)

	if code := outcode(t, pool, `select outcode from tools.delete_folder(1, 'trash')`); code != 3 {
		t.Fatalf("delete with a live lock: got %d, want 3", code)
	}
	if n := count(t, pool, `select count(*) from tools.note where userId = 1`); n != 3 {
		t.Fatalf("blocked delete removed rows: %d left", n)
	}
	expire(t, pool, locked)
	if code := outcode(t, pool, `select outcode from tools.delete_folder(1, 'TRASH')`); code != -1 {
		t.Fatalf("delete: got %d, want -1", code)
	}
	if got := folders(t, pool, 1); len(got) != 1 || got[0] != "trash2|keep" {
		t.Fatalf("after delete: %v", got)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_folder(1, 'trash')`); code != 1 {
		t.Fatalf("second delete: got %d, want 1", code)
	}
}

func TestServiceRoleCannotWriteTables(t *testing.T) {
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
	var code int16
	if err := tx.QueryRow(ctx, `select outcode from tools.create_note(1, '', 'via role', '')`).Scan(&code); err != nil || code != -1 {
		t.Fatalf("procedure as tools_service: code %d err %v", code, err)
	}
	if _, err := tx.Exec(ctx, `savepoint s`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update tools.note set title = 'direct'`); err == nil {
		t.Fatal("tools_service could update tools.note directly")
	}
}
