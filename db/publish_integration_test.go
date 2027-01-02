//go:build integration

package db

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
	"uuid"

	"tools/controller/folio"
	"tools/controller/userdata"
	"tools/internal/publish"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type beginResult struct {
	code      int16
	publicID  *string
	title     *string
	content   *string
	version   *int32
	updatedAt *time.Time
}

func beginPublish(t *testing.T, pool *pgxpool.Pool, userID, noteID int32, publicID string) beginResult {
	t.Helper()
	var r beginResult
	err := pool.QueryRow(context.Background(),
		`select outcode, publicId::text, title, content, noteVersion, noteUpdatedAt from tools.begin_publish($1, $2, $3)`,
		userID, noteID, publicID,
	).Scan(&r.code, &r.publicID, &r.title, &r.content, &r.version, &r.updatedAt)
	if err != nil {
		t.Fatalf("begin_publish: %v", err)
	}
	return r
}

func mustPublishSQL(t *testing.T, pool *pgxpool.Pool, userID, noteID int32) string {
	t.Helper()
	r := beginPublish(t, pool, userID, noteID, uuid.NewV4().String())
	if r.code != -1 || r.publicID == nil {
		t.Fatalf("begin_publish(%d): %d", noteID, r.code)
	}
	if code := outcode(t, pool, `select outcode from tools.finish_publish($1, $2, $3)`, userID, noteID, *r.version); code != -1 {
		t.Fatalf("finish_publish(%d): %d", noteID, code)
	}
	return *r.publicID
}

func publishedAt(t *testing.T, pool *pgxpool.Pool, noteID int32) (bool, *time.Time) {
	t.Helper()
	var at *time.Time
	err := pool.QueryRow(context.Background(), `select publishedAt from tools.published_note where noteId = $1`, noteID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return true, at
}

type listedNote struct {
	noteID           int32
	publicID         string
	title            string
	folder           string
	publishedVersion int32
	noteVersion      int32
}

func listPublishedSQL(t *testing.T, pool *pgxpool.Pool, userID int32) []listedNote {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`select noteId, publicId::text, title, folder, publishedVersion, noteVersion from tools.list_published($1)`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []listedNote
	for rows.Next() {
		var n listedNote
		if err := rows.Scan(&n.noteID, &n.publicID, &n.title, &n.folder, &n.publishedVersion, &n.noteVersion); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBeginPublish(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 10, "docs", "Readme", "# hello")
	first := uuid.NewV4().String()

	r := beginPublish(t, pool, 10, id, first)
	if r.code != -1 || r.publicID == nil || *r.publicID != first {
		t.Fatalf("begin: %+v", r)
	}
	if *r.title != "Readme" || *r.content != "# hello" || *r.version != 1 || r.updatedAt == nil {
		t.Fatalf("snapshot: %v %v %v %v", *r.title, *r.content, *r.version, r.updatedAt)
	}
	if exists, at := publishedAt(t, pool, id); !exists || at != nil {
		t.Fatalf("begin marks published: %v %v", exists, at)
	}

	r = beginPublish(t, pool, 10, id, uuid.NewV4().String())
	if r.code != -1 || *r.publicID != first {
		t.Fatalf("begin again: %d %v, want reused %s", r.code, r.publicID, first)
	}

	if r := beginPublish(t, pool, 11, id, uuid.NewV4().String()); r.code != 1 || r.publicID != nil {
		t.Fatalf("other user: %+v", r)
	}
	if r := beginPublish(t, pool, 10, 999999, uuid.NewV4().String()); r.code != 1 {
		t.Fatalf("missing note: %d", r.code)
	}
	if r := beginPublish(t, pool, 10, id, uuid.NewV7().String()); r.code != -1 || *r.publicID != first {
		t.Fatalf("existing id ignores the new one: %+v", r)
	}
	other := mustCreate(t, pool, 10, "", "Other", "x")
	if r := beginPublish(t, pool, 10, other, uuid.NewV7().String()); r.code != 2 {
		t.Fatalf("non-v4 public id: %d, want 2", r.code)
	}

	setupVault(t, pool, 10)
	secret, code := createEncrypted(t, pool, 10, "", "Secret", "fv1.abc", true)
	if code != -1 {
		t.Fatal(code)
	}
	if r := beginPublish(t, pool, 10, secret, uuid.NewV4().String()); r.code != 3 || r.content != nil || r.title != nil {
		t.Fatalf("encrypted: %+v", r)
	}
	if exists, _ := publishedAt(t, pool, secret); exists {
		t.Fatal("encrypted note got a public id")
	}
}

func TestPublishLimit(t *testing.T) {
	pool := setup(t)
	var maxPublished int32
	if err := pool.QueryRow(context.Background(), `select maxPublished from tools.note_limits(10)`).Scan(&maxPublished); err != nil || maxPublished != 50 {
		t.Fatalf("default maxPublished %d %v", maxPublished, err)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(10, 500, 52428800, 2)`); code != -1 {
		t.Fatalf("set quota: %d", code)
	}
	a := mustCreate(t, pool, 10, "", "a", "a")
	b := mustCreate(t, pool, 10, "", "b", "b")
	c := mustCreate(t, pool, 10, "", "c", "c")
	mustPublishSQL(t, pool, 10, a)
	if r := beginPublish(t, pool, 10, c, uuid.NewV4().String()); r.code != -1 {
		t.Fatalf("reserve c below the limit: %d", r.code)
	}
	mustPublishSQL(t, pool, 10, b)
	if r := beginPublish(t, pool, 10, c, uuid.NewV4().String()); r.code != 4 || r.publicID != nil {
		t.Fatalf("over the limit: %+v", r)
	}
	if r := beginPublish(t, pool, 10, a, uuid.NewV4().String()); r.code != -1 {
		t.Fatalf("republish at the limit: %d", r.code)
	}
	if code := outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, b); code != -1 {
		t.Fatalf("unpublish: %d", code)
	}
	if r := beginPublish(t, pool, 10, c, uuid.NewV4().String()); r.code != -1 {
		t.Fatalf("after unpublish: %d", r.code)
	}

	if code := outcode(t, pool, `select outcode from tools.set_note_quota(10, 400, 52428800)`); code != -1 {
		t.Fatalf("three-argument quota: %d", code)
	}
	var maxNotes int32
	if err := pool.QueryRow(context.Background(), `select maxNotes, maxPublished from tools.note_limits(10)`).Scan(&maxNotes, &maxPublished); err != nil {
		t.Fatal(err)
	}
	if maxNotes != 400 || maxPublished != 2 {
		t.Fatalf("three-argument quota kept %d %d", maxNotes, maxPublished)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(10, 400, 52428800, 1001)`); code != 4 {
		t.Fatalf("too many published: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(10, 400, 52428800, -1)`); code != 4 {
		t.Fatalf("negative published: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(11, 10, 1048576)`); code != -1 {
		t.Fatalf("new quota: %d", code)
	}
	if err := pool.QueryRow(context.Background(), `select maxPublished from tools.note_limits(11)`).Scan(&maxPublished); err != nil || maxPublished != 50 {
		t.Fatalf("new quota row maxPublished %d %v", maxPublished, err)
	}
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(11, 10, 1048576, 0)`); code != -1 {
		t.Fatalf("zero published: %d", code)
	}
	d := mustCreate(t, pool, 11, "", "d", "d")
	if r := beginPublish(t, pool, 11, d, uuid.NewV4().String()); r.code != 4 {
		t.Fatalf("limit 0: %d", r.code)
	}
}

func TestUnpublishKeepsID(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 10, "", "Note", "v1")
	publicID := mustPublishSQL(t, pool, 10, id)
	if exists, at := publishedAt(t, pool, id); !exists || at == nil {
		t.Fatal("finish didn't publish")
	}
	if code := outcode(t, pool, `select outcode from tools.finish_publish(11, $1, 1)`, id); code != 1 {
		t.Fatalf("finish for other user: %d", code)
	}

	var got *string
	var code int16
	if err := pool.QueryRow(context.Background(), `select outcode, publicId::text from tools.unpublish_note(11, $1)`, id).Scan(&code, &got); err != nil || code != 1 {
		t.Fatalf("unpublish other user: %d %v", code, err)
	}
	if err := pool.QueryRow(context.Background(), `select outcode, publicId::text from tools.unpublish_note(10, $1)`, id).Scan(&code, &got); err != nil || code != -1 || got == nil || *got != publicID {
		t.Fatalf("unpublish: %d %v %v", code, got, err)
	}
	if exists, at := publishedAt(t, pool, id); !exists || at != nil {
		t.Fatalf("unpublish should keep the reserved row: %v %v", exists, at)
	}
	if code := outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, id); code != 1 {
		t.Fatalf("unpublish twice: %d", code)
	}
	if again := mustPublishSQL(t, pool, 10, id); again != publicID {
		t.Fatalf("republish id %s, want %s", again, publicID)
	}
}

func TestListPublishedOutdated(t *testing.T) {
	pool := setup(t)
	editor := uuid.NewV7()
	a := mustCreate(t, pool, 10, "work", "A", "a")
	b := mustCreate(t, pool, 10, "", "B", "b")
	mustCreate(t, pool, 10, "", "C", "c")
	idA := mustPublishSQL(t, pool, 10, a)
	mustPublishSQL(t, pool, 10, b)
	mustPublishSQL(t, pool, 11, mustCreate(t, pool, 11, "", "Theirs", "t"))

	listed := listPublishedSQL(t, pool, 10)
	if len(listed) != 2 {
		t.Fatalf("listed %+v", listed)
	}
	for _, n := range listed {
		if n.noteVersion != n.publishedVersion {
			t.Fatalf("fresh publish outdated: %+v", n)
		}
	}

	lock(t, pool, a, 10, editor, false)
	if code, _ := save(t, pool, a, 10, editor, 1, "a2"); code != -1 {
		t.Fatalf("save: %d", code)
	}
	listed = listPublishedSQL(t, pool, 10)
	i := slices.IndexFunc(listed, func(n listedNote) bool { return n.noteID == a })
	if i < 0 || listed[i].publicID != idA || listed[i].noteVersion != 2 || listed[i].publishedVersion != 1 || listed[i].folder != "work" || listed[i].title != "A" {
		t.Fatalf("outdated: %+v", listed)
	}
	mustPublishSQL(t, pool, 10, a)
	listed = listPublishedSQL(t, pool, 10)
	i = slices.IndexFunc(listed, func(n listedNote) bool { return n.noteID == a })
	if listed[i].publishedVersion != 2 {
		t.Fatalf("republish version: %+v", listed[i])
	}

	outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, b)
	if listed := listPublishedSQL(t, pool, 10); len(listed) != 1 || listed[0].noteID != a {
		t.Fatalf("after unpublish %+v", listed)
	}
}

type ownedNote struct {
	userID           int32
	noteID           int32
	publicID         string
	title            string
	folder           string
	publishedAt      time.Time
	publishedVersion int32
	noteVersion      int32
}

func listAllPublishedSQL(t *testing.T, pool *pgxpool.Pool) []ownedNote {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`select userId, noteId, publicId::text, title, folder, publishedAt, publishedVersion, noteVersion from tools.list_all_published()`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []ownedNote
	for rows.Next() {
		var n ownedNote
		if err := rows.Scan(&n.userID, &n.noteID, &n.publicID, &n.title, &n.folder, &n.publishedAt, &n.publishedVersion, &n.noteVersion); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func setPublishedAt(t *testing.T, pool *pgxpool.Pool, noteID int32, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update tools.published_note set publishedAt = $2 where noteId = $1`, noteID, at); err != nil {
		t.Fatal(err)
	}
}

func TestListAllPublished(t *testing.T) {
	pool := setup(t)
	if listed := listAllPublishedSQL(t, pool); len(listed) != 0 {
		t.Fatalf("empty %+v", listed)
	}
	editor := uuid.NewV7()
	a := mustCreate(t, pool, 10, "work", "A", "a")
	b := mustCreate(t, pool, 11, "", "B", "b")
	c := mustCreate(t, pool, 12, "x/y", "C", "c")
	d := mustCreate(t, pool, 11, "", "D", "d")
	unpublished := mustCreate(t, pool, 10, "", "Unpublished", "u")
	reserved := mustCreate(t, pool, 12, "", "Reserved", "r")
	mustCreate(t, pool, 13, "", "Plain", "p")
	idA := mustPublishSQL(t, pool, 10, a)
	idB := mustPublishSQL(t, pool, 11, b)
	idC := mustPublishSQL(t, pool, 12, c)
	idD := mustPublishSQL(t, pool, 11, d)
	mustPublishSQL(t, pool, 10, unpublished)
	outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, unpublished)
	if r := beginPublish(t, pool, 12, reserved, uuid.NewV4().String()); r.code != -1 {
		t.Fatalf("reserve: %d", r.code)
	}

	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	setPublishedAt(t, pool, a, base)
	setPublishedAt(t, pool, b, base.Add(2*time.Hour))
	setPublishedAt(t, pool, c, base.Add(time.Hour))
	setPublishedAt(t, pool, d, base.Add(time.Hour))

	lock(t, pool, a, 10, editor, false)
	if code, _ := save(t, pool, a, 10, editor, 1, "a2"); code != -1 {
		t.Fatalf("save: %d", code)
	}

	listed := listAllPublishedSQL(t, pool)
	type row struct {
		user, note int32
		publicID   string
	}
	got := make([]row, 0, len(listed))
	for _, n := range listed {
		got = append(got, row{n.userID, n.noteID, n.publicID})
	}
	tie := []row{{12, c, idC}, {11, d, idD}}
	if d < c {
		tie[0], tie[1] = tie[1], tie[0]
	}
	want := append([]row{{11, b, idB}}, append(tie, row{10, a, idA})...)
	if !slices.Equal(got, want) {
		t.Fatalf("order\n got %+v\nwant %+v", got, want)
	}
	last := listed[len(listed)-1]
	if last.title != "A" || last.folder != "work" || last.noteVersion != 2 || last.publishedVersion != 1 || !last.publishedAt.Equal(base) {
		t.Fatalf("row %+v", last)
	}
	i := slices.IndexFunc(listed, func(n ownedNote) bool { return n.noteID == c })
	if listed[i].folder != "x/y" || listed[i].title != "C" || listed[i].noteVersion != listed[i].publishedVersion {
		t.Fatalf("row %+v", listed[i])
	}

	outcode(t, pool, `select outcode from tools.unpublish_note(11, $1)`, b)
	if listed := listAllPublishedSQL(t, pool); len(listed) != 3 || slices.ContainsFunc(listed, func(n ownedNote) bool { return n.noteID == b }) {
		t.Fatalf("after unpublish %+v", listed)
	}

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local role tools_service`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `select count(*) from tools.list_all_published()`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("list_all_published as service: %d %v", n, err)
	}
}

func TestDeleteReturnsPublicIDs(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	single := mustCreate(t, pool, 10, "", "Single", "s")
	publicID := mustPublishSQL(t, pool, 10, single)

	var code int16
	var got *string
	if err := pool.QueryRow(ctx, `select outcode, publicId::text from tools.delete_note($1, 10, null)`, single).Scan(&code, &got); err != nil || code != -1 || got == nil || *got != publicID {
		t.Fatalf("delete_note: %d %v %v", code, got, err)
	}
	if n := count(t, pool, `select count(*) from tools.published_note where noteId = $1`, single); n != 0 {
		t.Fatalf("published row left: %d", n)
	}

	reserved := mustCreate(t, pool, 10, "", "Reserved", "r")
	mustPublishSQL(t, pool, 10, reserved)
	outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, reserved)
	if err := pool.QueryRow(ctx, `select outcode, publicId::text from tools.delete_note($1, 10, null)`, reserved).Scan(&code, &got); err != nil || code != -1 || got != nil {
		t.Fatalf("delete unpublished note: %d %v %v", code, got, err)
	}
	if n := count(t, pool, `select count(*) from tools.published_note where noteId = $1`, reserved); n != 0 {
		t.Fatalf("reserved row left: %d", n)
	}

	plain := mustCreate(t, pool, 10, "", "Plain", "p")
	if err := pool.QueryRow(ctx, `select outcode, publicId::text from tools.delete_note($1, 10, null)`, plain).Scan(&code, &got); err != nil || code != -1 || got != nil {
		t.Fatalf("delete plain: %d %v %v", code, got, err)
	}

	x := mustCreate(t, pool, 10, "proj", "X", "x")
	y := mustCreate(t, pool, 10, "proj/sub", "Y", "y")
	z := mustCreate(t, pool, 10, "proj", "Z", "z")
	keep := mustCreate(t, pool, 10, "project", "Keep", "k")
	idX := mustPublishSQL(t, pool, 10, x)
	idY := mustPublishSQL(t, pool, 10, y)
	mustPublishSQL(t, pool, 10, z)
	outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, z)
	idKeep := mustPublishSQL(t, pool, 10, keep)

	var ids []string
	if err := pool.QueryRow(ctx, `select outcode, publicIds::text[] from tools.delete_folder(10, 'proj')`).Scan(&code, &ids); err != nil || code != -1 {
		t.Fatalf("delete_folder: %d %v", code, err)
	}
	slices.Sort(ids)
	want := []string{idX, idY}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("folder ids %v, want %v", ids, want)
	}
	if n := count(t, pool, `select count(*) from tools.published_note where userId = 10`); n != 1 {
		t.Fatalf("published rows left: %d", n)
	}
	if listed := listPublishedSQL(t, pool, 10); len(listed) != 1 || listed[0].publicID != idKeep {
		t.Fatalf("kept %+v", listed)
	}

	mustCreate(t, pool, 10, "plain", "N", "n")
	if err := pool.QueryRow(ctx, `select outcode, publicIds::text[] from tools.delete_folder(10, 'plain')`).Scan(&code, &ids); err != nil || code != -1 || len(ids) != 0 {
		t.Fatalf("delete folder without published notes: %d %v %v", code, ids, err)
	}
}

func TestSaveEncryptedPublished(t *testing.T) {
	pool := setup(t)
	editor := uuid.NewV7()
	setupVault(t, pool, 10)
	id := mustCreate(t, pool, 10, "", "Note", "hello")
	mustPublishSQL(t, pool, 10, id)
	lock(t, pool, id, 10, editor, false)

	if code, _ := saveEncrypted(t, pool, id, 10, editor, 1, "fv1.cipher", true); code != 12 {
		t.Fatalf("encrypt published: %d, want 12", code)
	}
	if noteEncrypted(t, pool, id) {
		t.Fatal("note encrypted anyway")
	}
	if code, _ := saveEncrypted(t, pool, id, 10, editor, 1, "plain update", false); code != -1 {
		t.Fatalf("plain save of published: %d", code)
	}
	outcode(t, pool, `select outcode from tools.unpublish_note(10, $1)`, id)
	if code, _ := saveEncrypted(t, pool, id, 10, editor, 2, "fv1.cipher", true); code != -1 {
		t.Fatalf("encrypt after unpublish: %d", code)
	}
	if r := beginPublish(t, pool, 10, id, uuid.NewV4().String()); r.code != 3 {
		t.Fatalf("publish encrypted: %d", r.code)
	}

	if code := outcode(t, pool, `select outcode from tools.finish_publish(10, $1, 3)`, id); code != 3 {
		t.Fatalf("finish on encrypted: %d", code)
	}

	outcode(t, pool, `select outcode from tools.release_note($1, 10, $2)`, id, editor.String())
	if code := outcode(t, pool, `select outcode from tools.reset_note_vault(10)`); code != -1 {
		t.Fatalf("reset: %d", code)
	}
	if n := count(t, pool, `select count(*) from tools.published_note where userId = 10`); n != 0 {
		t.Fatalf("reset left published rows: %d", n)
	}
}

func TestPublishedUserData(t *testing.T) {
	pool := setup(t)
	id := mustCreate(t, pool, 10, "", "Note", "x")
	mustPublishSQL(t, pool, 10, id)
	if _, err := pool.Exec(context.Background(), `insert into tools.published_note (noteId, userId, publicId) values (424242, 20, $1)`, uuid.NewV4().String()); err != nil {
		t.Fatal(err)
	}
	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{10, 20}) {
		t.Fatalf("list_user_ids %v", ids)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_user_data(20)`); code != -1 {
		t.Fatalf("purge: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_user_data(10)`); code != -1 {
		t.Fatalf("purge: %d", code)
	}
	if n := count(t, pool, `select count(*) from tools.published_note`); n != 0 {
		t.Fatalf("published rows left: %d", n)
	}
	if ids := listUserIDs(t, pool); len(ids) != 0 {
		t.Fatalf("list_user_ids after purge %v", ids)
	}
}

func TestServiceRoleCannotWritePublished(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `set local role tools_service`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select count(*) from tools.published_note`); err != nil {
		t.Fatalf("select: %v", err)
	}
	if _, err := tx.Exec(ctx, `savepoint s`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into tools.published_note (noteId, userId, publicId) values (1, 1, $1)`, uuid.NewV4().String()); err == nil {
		t.Fatal("tools_service inserted into published_note")
	}
	if _, err := tx.Exec(ctx, `rollback to savepoint s`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `select count(*) from tools.list_published(1)`).Scan(&n); err != nil {
		t.Fatalf("list_published as service: %v", err)
	}
}

type fakeStorage struct {
	mu        sync.Mutex
	objects   map[string][]byte
	deleted   []string
	putErr    error
	deleteErr error
	onDelete  func(key string)
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{objects: map[string][]byte{}}
}

func (f *fakeStorage) Put(_ context.Context, key string, body []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putErr != nil {
		return f.putErr
	}
	f.objects[key] = slices.Clone(body)
	return nil
}

func (f *fakeStorage) Delete(_ context.Context, key string) error {
	if f.onDelete != nil {
		f.onDelete(key)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.objects, key)
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *fakeStorage) object(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, ok := f.objects[key]
	return body, ok
}

type revalidateCall struct {
	auth        string
	contentType string
	body        string
}

type harness struct {
	pool     *pgxpool.Pool
	store    *fakeStorage
	pub      *publish.Publisher
	folio    tools.FolioServiceServer
	userdata tools.UserDataServiceServer
	calls    chan revalidateCall
	status   int
}

const revalidateSecret = "0123456789abcdef0123456789abcdef-secret"

func newHarness(t *testing.T, revalidateStatus int) *harness {
	t.Helper()
	h := &harness{pool: setup(t), store: newFakeStorage(), calls: make(chan revalidateCall, 64), status: revalidateStatus}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodPost && r.URL.Path == "/api/revalidate" {
			h.calls <- revalidateCall{auth: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type"), body: string(body)}
		}
		w.WriteHeader(h.status)
	}))
	t.Cleanup(srv.Close)
	h.pub = publish.NewWithStorage(h.store, publish.Config{
		PublicURL:        "https://folio.example.com",
		RevalidateURL:    srv.URL + "/api/revalidate",
		RevalidateSecret: revalidateSecret,
	})
	h.folio = folio.NewServer(h.pool, h.pub)
	h.userdata = userdata.NewServer(h.pool, h.pub)
	return h
}

func (h *harness) revalidated(t *testing.T) []revalidateCall {
	t.Helper()
	h.pub.Wait()
	var out []revalidateCall
	for {
		select {
		case c := <-h.calls:
			out = append(out, c)
		default:
			return out
		}
	}
}

func isV4(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s && s[14] == '4' && slices.Contains([]byte("89ab"), s[19])
}

func wantCode(t *testing.T, err error, code codes.Code, msg string) {
	t.Helper()
	if status.Code(err) != code || (msg != "" && status.Convert(err).Message() != msg) {
		t.Fatalf("error %v, want %v %q", err, code, msg)
	}
}

func TestPublishHandler(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	id := mustCreate(t, h.pool, 10, "docs", `Plan <&> "q"`, "# Title\n\n<b>raw</b> & more")
	var updatedAt time.Time
	if err := h.pool.QueryRow(ctx, `select updatedAt from tools.note where id = $1`, id).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}

	res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if !isV4(res.GetPublicId()) {
		t.Fatalf("public id %q is not a lowercase v4 uuid", res.GetPublicId())
	}
	if res.GetUrl() != "https://folio.example.com/"+res.GetPublicId() {
		t.Fatalf("url %q", res.GetUrl())
	}
	body, ok := h.store.object("notes/" + res.GetPublicId() + ".json")
	if !ok {
		t.Fatalf("object missing: %v", h.store.objects)
	}
	want := `{"v":1,"title":"Plan <&> \"q\"","updated_at":"` + updatedAt.UTC().Format(time.RFC3339) + `","markdown":"# Title\n\n<b>raw</b> & more"}`
	if string(body) != want {
		t.Fatalf("object\n got %s\nwant %s", body, want)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil || len(decoded) != 4 || decoded["v"] != float64(1) {
		t.Fatalf("decoded %v %v", decoded, err)
	}
	if _, err := time.Parse(time.RFC3339, decoded["updated_at"].(string)); err != nil || decoded["updated_at"].(string)[len(decoded["updated_at"].(string))-1] != 'Z' {
		t.Fatalf("updated_at %v", decoded["updated_at"])
	}
	if exists, at := publishedAt(t, h.pool, id); !exists || at == nil {
		t.Fatal("not marked published")
	}

	calls := h.revalidated(t)
	if len(calls) != 1 || calls[0].auth != "Bearer "+revalidateSecret || calls[0].contentType != "application/json" || calls[0].body != `{"id":"`+res.GetPublicId()+`"}` {
		t.Fatalf("revalidate calls %+v", calls)
	}

	again, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil || again.GetPublicId() != res.GetPublicId() {
		t.Fatalf("update published copy: %v %v", again, err)
	}

	list, err := h.folio.ListNotes(ctx, &tools.SimpleRequest{UserId: 10})
	if err != nil {
		t.Fatal(err)
	}
	if n := list.GetNotes()[0]; !n.GetPublished() || n.GetPublicId() != res.GetPublicId() {
		t.Fatalf("list summary %v", n)
	}
	if q := list.GetQuota(); q.GetMaxPublished() != 50 || q.GetUsedPublished() != 1 {
		t.Fatalf("list quota %v", q)
	}
	note, err := h.folio.GetNote(ctx, &tools.GetNoteRequest{UserId: 10, Id: id})
	if err != nil || !note.GetSummary().GetPublished() || note.GetSummary().GetPublicId() != res.GetPublicId() {
		t.Fatalf("get note %v %v", note, err)
	}
	quota, err := h.folio.GetNoteQuota(ctx, &tools.TargetQuotaRequest{UserId: 1, TargetUserId: 10})
	if err != nil || quota.GetUsedPublished() != 1 || quota.GetMaxPublished() != 50 {
		t.Fatalf("quota %v %v", quota, err)
	}
	quota, err = h.folio.SetNoteQuota(ctx, &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 10, MaxNotes: 500, MaxBytes: 52428800, MaxPublished: proto.Int32(7)})
	if err != nil || quota.GetMaxPublished() != 7 {
		t.Fatalf("set quota %v %v", quota, err)
	}
	quota, err = h.folio.SetNoteQuota(ctx, &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 10, MaxNotes: 400, MaxBytes: 52428800})
	if err != nil || quota.GetMaxPublished() != 7 || quota.GetMaxNotes() != 400 {
		t.Fatalf("set quota without max_published %v %v", quota, err)
	}

	editor := uuid.NewV7()
	lock(t, h.pool, id, 10, editor, false)
	saved, err := h.folio.SaveNote(ctx, &tools.SaveNoteRequest{UserId: 10, Id: id, EditorId: editor.String(), Version: 1, Content: "changed"})
	if err != nil || !saved.GetPublished() || saved.GetPublicId() != res.GetPublicId() {
		t.Fatalf("save keeps publish state %v %v", saved, err)
	}
	renamed, err := h.folio.RenameNote(ctx, &tools.RenameNoteRequest{UserId: 10, Id: id, Folder: "docs", Title: "Renamed", EditorId: proto.String(editor.String())})
	if err != nil || !renamed.GetPublished() {
		t.Fatalf("rename keeps publish state %v %v", renamed, err)
	}
	published, err := h.folio.ListPublished(ctx, &tools.SimpleRequest{UserId: 10})
	if err != nil || !published.GetPublishingEnabled() || len(published.GetNotes()) != 1 {
		t.Fatalf("list published %v %v", published, err)
	}
	p := published.GetNotes()[0]
	if p.GetId() != id || p.GetPublicId() != res.GetPublicId() || p.GetUrl() != res.GetUrl() || p.GetTitle() != "Renamed" || p.GetFolder() != "docs" || !p.GetOutdated() || p.GetPublishedAt() == nil {
		t.Fatalf("published note %v", p)
	}

	setupVault(t, h.pool, 10)
	_, err = h.folio.SaveNote(ctx, &tools.SaveNoteRequest{UserId: 10, Id: id, EditorId: editor.String(), Version: 2, Content: "fv1.x", Encrypted: true})
	wantCode(t, err, codes.FailedPrecondition, "Unpublish this note before encrypting it")
}

func TestPublishHandlerErrors(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()

	_, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: 999999})
	wantCode(t, err, codes.NotFound, "Note not found")

	setupVault(t, h.pool, 10)
	secret, _ := createEncrypted(t, h.pool, 10, "", "Secret", "fv1.abc", true)
	_, err = h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: secret})
	wantCode(t, err, codes.FailedPrecondition, "Remove encryption before publishing")

	outcode(t, h.pool, `select outcode from tools.set_note_quota(10, 500, 52428800, 1)`)
	a := mustCreate(t, h.pool, 10, "", "a", "a")
	b := mustCreate(t, h.pool, 10, "", "b", "b")
	if _, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: a}); err != nil {
		t.Fatal(err)
	}
	_, err = h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: b})
	wantCode(t, err, codes.ResourceExhausted, "Publish limit reached")

	_, err = h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 10, Id: b})
	wantCode(t, err, codes.NotFound, "This note isn't published")
	_, err = h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 11, Id: a})
	wantCode(t, err, codes.NotFound, "This note isn't published")
	if len(h.store.objects) != 1 {
		t.Fatalf("objects %v", h.store.objects)
	}
}

func TestPublishRevalidateFailure(t *testing.T) {
	h := newHarness(t, http.StatusInternalServerError)
	ctx := context.Background()
	id := mustCreate(t, h.pool, 10, "", "Note", "x")
	res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil {
		t.Fatalf("publish failed on revalidate error: %v", err)
	}
	if calls := h.revalidated(t); len(calls) != 1 {
		t.Fatalf("revalidate calls %+v", calls)
	}
	if exists, at := publishedAt(t, h.pool, id); !exists || at == nil {
		t.Fatal("not published")
	}
	if _, ok := h.store.object("notes/" + res.GetPublicId() + ".json"); !ok {
		t.Fatal("object missing")
	}

	unreachable := publish.NewWithStorage(h.store, publish.Config{PublicURL: "https://folio.example.com", RevalidateURL: "http://127.0.0.1:1/api/revalidate", RevalidateSecret: revalidateSecret})
	if _, err := folio.NewServer(h.pool, unreachable).PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id}); err != nil {
		t.Fatalf("publish failed on unreachable revalidate: %v", err)
	}
	unreachable.Wait()
}

func TestPublishStorageFailure(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	id := mustCreate(t, h.pool, 10, "", "Note", "x")
	h.store.putErr = errors.New("r2 down")

	_, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	wantCode(t, err, codes.Unavailable, "Couldn't reach storage, try again")
	if _, at := publishedAt(t, h.pool, id); at != nil {
		t.Fatal("marked published after a storage failure")
	}
	if listed := listPublishedSQL(t, h.pool, 10); len(listed) != 0 {
		t.Fatalf("listed %+v", listed)
	}
	if calls := h.revalidated(t); len(calls) != 0 {
		t.Fatalf("revalidated after a failed upload: %+v", calls)
	}

	h.store.putErr = nil
	res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil {
		t.Fatal(err)
	}
	h.store.deleteErr = errors.New("r2 down")
	_, err = h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 10, Id: id})
	wantCode(t, err, codes.Unavailable, "Couldn't reach storage, try again")
	if _, at := publishedAt(t, h.pool, id); at == nil {
		t.Fatal("unpublished in the database although the object is still there")
	}
	if _, ok := h.store.object("notes/" + res.GetPublicId() + ".json"); !ok {
		t.Fatal("object gone")
	}
}

func TestUnpublishHandler(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	id := mustCreate(t, h.pool, 10, "", "Note", "x")
	res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil {
		t.Fatal(err)
	}
	h.revalidated(t)
	key := "notes/" + res.GetPublicId() + ".json"

	if _, err := h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 10, Id: id}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.object(key); ok {
		t.Fatal("object still there")
	}
	if exists, at := publishedAt(t, h.pool, id); !exists || at != nil {
		t.Fatalf("row %v %v", exists, at)
	}
	if calls := h.revalidated(t); len(calls) != 1 || calls[0].body != `{"id":"`+res.GetPublicId()+`"}` {
		t.Fatalf("revalidate %+v", calls)
	}
	list, err := h.folio.ListNotes(ctx, &tools.SimpleRequest{UserId: 10})
	if err != nil || list.GetNotes()[0].GetPublished() || list.GetNotes()[0].GetPublicId() != "" {
		t.Fatalf("list after unpublish %v %v", list, err)
	}

	again, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	if err != nil || again.GetPublicId() != res.GetPublicId() {
		t.Fatalf("republish %v %v", again, err)
	}

	admin, err := h.folio.AdminListPublished(ctx, &tools.TargetPublishedRequest{UserId: 1, TargetUserId: 10})
	if err != nil || len(admin.GetNotes()) != 1 || admin.GetNotes()[0].GetPublicId() != res.GetPublicId() {
		t.Fatalf("admin list %v %v", admin, err)
	}
	if _, err := h.folio.AdminUnpublishNote(ctx, &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 10, Id: id}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.object(key); ok {
		t.Fatal("admin unpublish left the object")
	}
	_, err = h.folio.AdminUnpublishNote(ctx, &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 11, Id: id})
	wantCode(t, err, codes.NotFound, "")
}

func TestAdminListAllPublishedHandler(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	empty, err := h.folio.AdminListAllPublished(ctx, &tools.SimpleRequest{UserId: 1})
	if err != nil || !empty.GetPublishingEnabled() || len(empty.GetNotes()) != 0 {
		t.Fatalf("empty %v %v", empty, err)
	}

	a := mustCreate(t, h.pool, 10, "docs", "A", "a")
	b := mustCreate(t, h.pool, 11, "", "B", "b")
	gone := mustCreate(t, h.pool, 12, "", "Gone", "g")
	mustCreate(t, h.pool, 13, "", "Plain", "p")
	ids := map[int32]string{}
	for _, n := range []struct{ user, id int32 }{{10, a}, {11, b}, {12, gone}} {
		res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: n.user, Id: n.id})
		if err != nil {
			t.Fatal(err)
		}
		ids[n.id] = res.GetPublicId()
	}
	if _, err := h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 12, Id: gone}); err != nil {
		t.Fatal(err)
	}
	h.revalidated(t)
	setPublishedAt(t, h.pool, a, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC))
	setPublishedAt(t, h.pool, b, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	editor := uuid.NewV7()
	lock(t, h.pool, b, 11, editor, false)
	if code, _ := save(t, h.pool, b, 11, editor, 1, "b2"); code != -1 {
		t.Fatalf("save: %d", code)
	}

	res, err := h.folio.AdminListAllPublished(ctx, &tools.SimpleRequest{UserId: 1})
	if err != nil || !res.GetPublishingEnabled() || len(res.GetNotes()) != 2 {
		t.Fatalf("list all %v %v", res, err)
	}
	first, second := res.GetNotes()[0], res.GetNotes()[1]
	if first.GetUserId() != 10 || first.GetId() != a || first.GetPublicId() != ids[a] || first.GetUrl() != "https://folio.example.com/"+ids[a] ||
		first.GetTitle() != "A" || first.GetFolder() != "docs" || first.GetOutdated() || !first.GetPublishedAt().AsTime().Equal(time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("first %v", first)
	}
	if second.GetUserId() != 11 || second.GetId() != b || second.GetPublicId() != ids[b] || second.GetUrl() != "https://folio.example.com/"+ids[b] || !second.GetOutdated() {
		t.Fatalf("second %v", second)
	}

	disabled := folio.NewServer(h.pool, publish.New(publish.Config{PublicURL: "https://folio.example.com"}))
	res, err = disabled.AdminListAllPublished(ctx, &tools.SimpleRequest{UserId: 1})
	if err != nil || res.GetPublishingEnabled() || len(res.GetNotes()) != 2 || res.GetNotes()[0].GetUrl() != "https://folio.example.com/"+ids[a] {
		t.Fatalf("disabled list all %v %v", res, err)
	}
}

func TestDeleteHandlersRemoveObjects(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	single := mustCreate(t, h.pool, 10, "", "Single", "s")
	x := mustCreate(t, h.pool, 10, "proj", "X", "x")
	y := mustCreate(t, h.pool, 10, "proj/sub", "Y", "y")
	keep := mustCreate(t, h.pool, 10, "", "Keep", "k")
	ids := map[int32]string{}
	for _, id := range []int32{single, x, y, keep} {
		res, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
		if err != nil {
			t.Fatal(err)
		}
		ids[id] = "notes/" + res.GetPublicId() + ".json"
	}
	h.revalidated(t)

	if _, err := h.folio.DeleteNote(ctx, &tools.DeleteNoteRequest{UserId: 10, Id: single}); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.store.object(ids[single]); ok {
		t.Fatal("delete note left the object")
	}
	if _, err := h.folio.DeleteFolder(ctx, &tools.DeleteFolderRequest{UserId: 10, Folder: "proj"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int32{x, y} {
		if _, ok := h.store.object(ids[id]); ok {
			t.Fatalf("delete folder left %s", ids[id])
		}
	}
	if _, ok := h.store.object(ids[keep]); !ok {
		t.Fatal("unrelated object deleted")
	}
	if calls := h.revalidated(t); len(calls) != 3 {
		t.Fatalf("revalidate calls %+v", calls)
	}
	if n := count(t, h.pool, `select count(*) from tools.published_note`); n != 1 {
		t.Fatalf("published rows %d", n)
	}
}

func TestPurgeRemovesObjectsFirst(t *testing.T) {
	h := newHarness(t, http.StatusOK)
	ctx := context.Background()
	a := mustCreate(t, h.pool, 10, "", "A", "a")
	b := mustCreate(t, h.pool, 10, "", "B", "b")
	other := mustCreate(t, h.pool, 11, "", "Other", "o")
	for _, n := range []struct{ user, id int32 }{{10, a}, {10, b}, {11, other}} {
		if _, err := h.folio.PublishNote(ctx, &tools.PublishNoteRequest{UserId: n.user, Id: n.id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.folio.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 10, Id: b}); err != nil {
		t.Fatal(err)
	}
	h.revalidated(t)

	h.store.deleteErr = errors.New("r2 down")
	_, err := h.userdata.PurgeUser(ctx, &tools.PurgeUserRequest{UserId: 1, TargetUserId: 10})
	wantCode(t, err, codes.Unavailable, "Couldn't reach storage, try again")
	if n := count(t, h.pool, `select count(*) from tools.note where userId = 10`); n != 2 {
		t.Fatalf("data deleted although storage failed: %d", n)
	}

	h.store.deleteErr = nil
	var mu sync.Mutex
	rowsAtDelete := map[string]int{}
	h.store.onDelete = func(key string) {
		var notes int
		if err := h.pool.QueryRow(context.Background(), `select count(*) from tools.published_note where userId = 10`).Scan(&notes); err != nil {
			t.Error(err)
		}
		mu.Lock()
		rowsAtDelete[key] = notes
		mu.Unlock()
	}
	before := len(h.store.deleted)
	if _, err := h.userdata.PurgeUser(ctx, &tools.PurgeUserRequest{UserId: 1, TargetUserId: 10}); err != nil {
		t.Fatal(err)
	}
	if len(h.store.deleted)-before != 2 {
		t.Fatalf("deleted %v", h.store.deleted[before:])
	}
	for key, n := range rowsAtDelete {
		if n != 2 {
			t.Fatalf("%s deleted after the data (%d rows left)", key, n)
		}
	}
	if len(h.store.objects) != 1 {
		t.Fatalf("objects left %v", h.store.objects)
	}
	if n := count(t, h.pool, `select count(*) from tools.published_note where userId = 10`); n != 0 {
		t.Fatalf("published rows left %d", n)
	}
	if n := count(t, h.pool, `select count(*) from tools.note where userId = 10`); n != 0 {
		t.Fatalf("notes left %d", n)
	}

	h.store.onDelete = nil
	if _, err := h.userdata.PurgeUser(ctx, &tools.PurgeUserRequest{UserId: 1, TargetUserId: 10}); err != nil {
		t.Fatalf("purge again: %v", err)
	}
}

func TestPublishingDisabled(t *testing.T) {
	pool := setup(t)
	ctx := context.Background()
	pub := publish.New(publish.Config{PublicURL: "https://folio.example.com"})
	if pub.Enabled() {
		t.Fatal("enabled without R2 config")
	}
	server := folio.NewServer(pool, pub)
	id := mustCreate(t, pool, 10, "", "Note", "x")

	_, err := server.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 10, Id: id})
	wantCode(t, err, codes.Unavailable, "Publishing isn't configured")
	_, err = server.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 10, Id: id})
	wantCode(t, err, codes.Unavailable, "Publishing isn't configured")
	_, err = server.AdminUnpublishNote(ctx, &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 10, Id: id})
	wantCode(t, err, codes.Unavailable, "Publishing isn't configured")
	if n := count(t, pool, `select count(*) from tools.published_note`); n != 0 {
		t.Fatalf("rows %d", n)
	}

	res, err := server.ListPublished(ctx, &tools.SimpleRequest{UserId: 10})
	if err != nil || res.GetPublishingEnabled() || len(res.GetNotes()) != 0 {
		t.Fatalf("list %v %v", res, err)
	}
	res, err = server.AdminListPublished(ctx, &tools.TargetPublishedRequest{UserId: 1, TargetUserId: 10})
	if err != nil || res.GetPublishingEnabled() {
		t.Fatalf("admin list %v %v", res, err)
	}

	if _, err := userdata.NewServer(pool, pub).PurgeUser(ctx, &tools.PurgeUserRequest{UserId: 1, TargetUserId: 10}); err != nil {
		t.Fatalf("purge without published notes: %v", err)
	}
	other := mustCreate(t, pool, 12, "", "Published", "p")
	mustPublishSQL(t, pool, 12, other)
	_, err = userdata.NewServer(pool, pub).PurgeUser(ctx, &tools.PurgeUserRequest{UserId: 1, TargetUserId: 12})
	wantCode(t, err, codes.Unavailable, "Publishing isn't configured")
	if n := count(t, pool, `select count(*) from tools.note where userId = 12`); n != 1 {
		t.Fatalf("purged without deleting the object: %d", n)
	}
}
