//go:build integration

package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"tools/controller/folio"
	"uuid"

	"github.com/Aditya-0011/common/contracts/go/tools"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type historian struct {
	t       *testing.T
	pool    *pgxpool.Pool
	srv     tools.FolioServiceServer
	user    int32
	id      int32
	version int32
	editor  uuid.UUID
}

func newHistorian(t *testing.T, pool *pgxpool.Pool, user int32, folder, title, content string) *historian {
	t.Helper()
	h := &historian{t: t, pool: pool, srv: folio.NewServer(pool, nil), user: user, version: 1, editor: uuid.NewV7()}
	h.id = mustCreate(t, pool, user, folder, title, content)
	h.lock()
	return h
}

func (h *historian) lock() {
	h.t.Helper()
	if !lock(h.t, h.pool, h.id, h.user, h.editor, true).acquired {
		h.t.Fatal("lock not acquired")
	}
}

func (h *historian) save(content, source string) {
	h.t.Helper()
	res, err := h.srv.SaveNote(h.t.Context(), &tools.SaveNoteRequest{
		UserId: h.user, Id: h.id, EditorId: h.editor.String(), Version: h.version, Content: content, History: source != "", Source: source,
	})
	if err != nil {
		h.t.Fatalf("save %.20q: %v", content, err)
	}
	h.version = res.GetVersion()
}

func (h *historian) versions() []*tools.NoteVersion {
	h.t.Helper()
	res, err := h.srv.ListNoteVersions(h.t.Context(), &tools.ListNoteVersionsRequest{UserId: h.user, Id: h.id})
	if err != nil {
		h.t.Fatal(err)
	}
	return res.GetVersions()
}

func (h *historian) contents() []string {
	h.t.Helper()
	var out []string
	for _, v := range h.versions() {
		res, err := h.srv.GetNoteVersion(h.t.Context(), &tools.GetNoteVersionRequest{UserId: h.user, Id: h.id, VersionId: v.GetId()})
		if err != nil {
			h.t.Fatal(err)
		}
		out = append(out, res.GetContent())
	}
	return out
}

func (h *historian) want(want ...string) {
	h.t.Helper()
	if got := h.contents(); fmt.Sprint(got) != fmt.Sprint(want) {
		h.t.Fatalf("history = %q, want %q", got, want)
	}
}

func (h *historian) age(interval string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), `update tools.note_version set createdAt = createdAt - $2::interval where noteId = $1`, h.id, interval); err != nil {
		h.t.Fatal(err)
	}
}

func TestHistoryOnlyForAgents(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", "one")

	h.save("two", "")
	h.want()

	h.save("three", "Claude")
	h.want("two")
	if v := h.versions()[0]; v.GetSource() != "Claude" || v.GetVersion() != 2 || v.GetSize() != 3 || v.GetRestore() || v.GetCreatedAt() == nil {
		t.Fatalf("version = %v", v)
	}

	h.save("three", "ChatGPT")
	h.want("two")
}

func TestHistoryGroupsOneConnectionsEdits(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", "one")

	h.save("two", "Claude")
	h.save("three", "Claude")
	h.save("four", "Claude")
	h.want("one")

	h.save("five", "ChatGPT")
	h.want("four", "one")

	h.save("six", "Claude")
	h.want("five", "four", "one")

	h.save("mine", "")
	h.save("seven", "Claude")
	h.want("mine", "five", "four", "one")

	h.age("11 minutes")
	h.save("eight", "Claude")
	h.want("seven", "mine", "five", "four", "one")
}

func TestHistoryLimits(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", "0")
	for i := range 25 {
		h.save(fmt.Sprint(i+1), fmt.Sprint("agent ", i))
	}
	got := h.contents()
	if len(got) != 20 || got[0] != "24" || got[19] != "5" {
		t.Fatalf("kept %d: %v", len(got), got)
	}

	h.age("31 days")
	h.want()
	if n := count(t, pool, `select count(*) from tools.note_version`); n != 20 {
		t.Fatalf("%d rows before the next save, want 20", n)
	}
	h.save("human", "")
	if n := count(t, pool, `select count(*) from tools.note_version`); n != 0 {
		t.Fatalf("%d expired rows left after a save", n)
	}
}

func TestHistoryStorageLimit(t *testing.T) {
	pool := setup(t)
	big := strings.Repeat("x", 1<<20-1)
	var notes []*historian
	for n := range 3 {
		h := newHistorian(t, pool, 1, "", fmt.Sprint("Note ", n), big+"0")
		for i := range 18 {
			h.save(big+fmt.Sprint(i%2+1), fmt.Sprint("agent ", i))
		}
		notes = append(notes, h)
	}
	if n := count(t, pool, `select sum(size) from tools.note_version where userId = 1`); n > 52428800 {
		t.Fatalf("history uses %d bytes", n)
	}
	if a, c := len(notes[0].versions()), len(notes[2].versions()); a != 14 || c != 18 {
		t.Fatalf("oldest note keeps %d, newest %d; want 14 and 18", a, c)
	}
}

func TestRestoreVersion(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", "good")
	h.save("bad", "Claude")
	old := h.versions()[0].GetId()

	restore := func(user, versionID, version int32, editor *string) (*tools.NoteSummary, error) {
		return h.srv.RestoreNoteVersion(t.Context(), &tools.RestoreNoteVersionRequest{UserId: user, Id: h.id, VersionId: versionID, Version: version, EditorId: editor})
	}
	fails := func(name string, err error, want codes.Code) {
		t.Helper()
		if status.Code(err) != want {
			t.Fatalf("%s: %v, want %v", name, err, want)
		}
	}

	_, err := restore(1, old, 2, nil)
	fails("while another session edits", err, codes.Aborted)
	expire(t, pool, h.id)
	_, err = restore(2, old, 2, nil)
	fails("another user's note", err, codes.NotFound)
	_, err = restore(1, old, 1, nil)
	fails("stale version", err, codes.Aborted)
	_, err = restore(1, old+99, 2, nil)
	fails("unknown version", err, codes.NotFound)
	other := newHistorian(t, pool, 1, "", "Other", "x")
	_, err = h.srv.RestoreNoteVersion(t.Context(), &tools.RestoreNoteVersionRequest{UserId: 1, Id: other.id, VersionId: old, Version: 1, EditorId: new(other.editor.String())})
	fails("another note's version", err, codes.NotFound)
	h.want("good")

	res, err := restore(1, old, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	note, err := h.srv.GetNote(t.Context(), &tools.GetNoteRequest{UserId: 1, Id: h.id})
	if err != nil || note.GetContent() != "good" || res.GetVersion() != 3 || res.GetSize() != 4 {
		t.Fatalf("after restore: %v %v %v", note, res, err)
	}
	h.want("bad", "good")
	if v := h.versions()[0]; !v.GetRestore() || v.GetSource() != "" {
		t.Fatalf("restore copy = %v", v)
	}

	_, err = h.srv.GetNoteVersion(t.Context(), &tools.GetNoteVersionRequest{UserId: 2, Id: h.id, VersionId: old})
	fails("reading another user's version", err, codes.NotFound)
	if res, err := h.srv.ListNoteVersions(t.Context(), &tools.ListNoteVersionsRequest{UserId: 2, Id: h.id}); err != nil || len(res.GetVersions()) != 0 {
		t.Fatalf("another user lists %v %v", res, err)
	}
}

func TestRestoreRespectsStorageLimit(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", strings.Repeat("a", 900_000))
	h.save("short", "Claude")
	if code := outcode(t, pool, `select outcode from tools.set_note_quota(1, 50, 1048576)`); code != -1 {
		t.Fatal(code)
	}
	mustCreate(t, pool, 1, "", "Filler", strings.Repeat("b", 500_000))
	_, err := h.srv.RestoreNoteVersion(t.Context(), &tools.RestoreNoteVersionRequest{UserId: 1, Id: h.id, VersionId: h.versions()[0].GetId(), Version: 2, EditorId: new(h.editor.String())})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("restore over quota: %v", err)
	}
}

func TestHistoryIsRemovedWithItsNote(t *testing.T) {
	pool := setup(t)
	left := func(noteID int32) int {
		return count(t, pool, `select count(*) from tools.note_version where noteId = $1`, noteID)
	}

	keep := newHistorian(t, pool, 1, "keep", "Keep", "a")
	keep.save("b", "Claude")

	single := newHistorian(t, pool, 1, "", "Single", "a")
	single.save("b", "Claude")
	if code := outcode(t, pool, `select outcode from tools.delete_note($1, 1, $2)`, single.id, single.editor); code != -1 || left(single.id) != 0 {
		t.Fatalf("delete note: %d, %d left", code, left(single.id))
	}

	nested := newHistorian(t, pool, 1, "drop/sub", "Nested", "a")
	nested.save("b", "Claude")
	expire(t, pool, nested.id)
	if code := outcode(t, pool, `select outcode from tools.delete_folder(1, 'drop')`); code != -1 || left(nested.id) != 0 {
		t.Fatalf("delete folder: %d, %d left", code, left(nested.id))
	}

	if code := setupVault(t, pool, 1); code != -1 {
		t.Fatal(code)
	}
	sealed := newHistorian(t, pool, 1, "", "Sealed", "a")
	sealed.save("b", "Claude")
	if code, _ := saveEncrypted(t, pool, sealed.id, 1, sealed.editor, 2, "fv1.secret", true); code != -1 || left(sealed.id) != 0 {
		t.Fatalf("encrypt: %d, %d left", code, left(sealed.id))
	}
	sealed.version = 3
	sealed.save("plain again", "Claude")
	if left(sealed.id) != 0 {
		t.Fatal("encrypted text was copied into history")
	}

	if left(keep.id) != 1 {
		t.Fatalf("unrelated note has %d versions, want 1", left(keep.id))
	}

	other := newHistorian(t, pool, 2, "", "Other", "a")
	other.save("b", "Claude")
	if code := outcode(t, pool, `select outcode from tools.delete_user_data(1)`); code != -1 {
		t.Fatal(code)
	}
	if n := count(t, pool, `select count(*) from tools.note_version where userId = 1`); n != 0 || left(other.id) != 1 {
		t.Fatalf("purge left %d for user 1 and %d for user 2", n, left(other.id))
	}
	if _, err := pool.Exec(t.Context(), `delete from tools.note where userId = 2`); err != nil {
		t.Fatal(err)
	}
	if ids := listUserIDs(t, pool); len(ids) != 1 || ids[0] != 2 {
		t.Fatalf("orphaned history isn't reported: %v", ids)
	}
}

func searchTitles(t *testing.T, srv tools.FolioServiceServer, user int32, query string, typing bool, folders ...string) string {
	t.Helper()
	res, err := srv.SearchNotes(t.Context(), &tools.SearchNotesRequest{UserId: user, Query: query, Typing: typing, Folders: folders})
	if err != nil {
		t.Fatalf("search %q: %v", query, err)
	}
	var titles []string
	for _, m := range res.GetMatches() {
		titles = append(titles, m.GetNote().GetTitle())
	}
	return strings.Join(titles, ",")
}

func TestSearchNotes(t *testing.T) {
	pool := setup(t)
	srv := folio.NewServer(pool, nil)
	tail := strings.Repeat("filler words ", 25_000) + "zebra 100% done"
	mustCreate(t, pool, 1, "work", "Server Costs", "The bill is due.\nCertificates renew nightly while running.")
	mustCreate(t, pool, 1, "work/deep", "Certificate List", "Open every site.")
	mustCreate(t, pool, 1, "workshop", "Tools", "A certificate for the saw, and a hammer.")
	mustCreate(t, pool, 1, "", "Long", tail)
	mustCreate(t, pool, 1, "", "日本", "東京 サーバー の 証明書")
	mustCreate(t, pool, 2, "", "Theirs", "certificate hammer zebra")
	setupVault(t, pool, 1)
	createEncrypted(t, pool, 1, "", "Sealed certificate", "fv1.certificate", true)

	for _, c := range []struct {
		name, query string
		typing      bool
		folders     []string
		want        string
	}{
		{"word forms, title first", "certificate", false, nil, "Certificate List,Tools,Server Costs"},
		{"all words", "certificate hammer", false, nil, "Tools"},
		{"excluded word", "certificate -hammer", false, nil, "Certificate List,Server Costs"},
		{"either word", "hammer or nightly", false, nil, "Tools,Server Costs"},
		{"phrase", `"renew nightly"`, false, nil, "Server Costs"},
		{"only an excluded word", "-hammer", false, nil, ""},
		{"typing skips title matches", "certificate", true, nil, "Tools,Server Costs"},
		{"typing a prefix", "ham", true, nil, "Tools"},
		{"typing past the word stem", "runni", true, nil, "Server Costs"},
		{"typing part of a word", "ightl", true, nil, "Server Costs"},
		{"beyond the indexed part", "zebra", false, nil, "Long"},
		{"percent sign is literal", "100% done", true, nil, "Long"},
		{"underscore is literal", "z_bra", true, nil, ""},
		{"another language", "証明書", false, nil, "日本"},
		{"part of a word in another language", "明書", true, nil, "日本"},
		{"folder and subfolders only", "certificate", false, []string{"work"}, "Certificate List,Server Costs"},
		{"two folders", "certificate", false, []string{"work/deep", "workshop"}, "Certificate List,Tools"},
		{"folder limit covers the direct scan", "zebra", false, []string{"work"}, ""},
		{"nothing", "qqqq", false, nil, ""},
		{"spaces", "   ", true, nil, ""},
		{"operators while typing", `it's a\ :* & | ! ( "x`, true, nil, ""},
		{"operators", `it's a\ :* & | ! ( "x`, false, nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := searchTitles(t, srv, 1, c.query, c.typing, c.folders...); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}

	res, err := srv.SearchNotes(t.Context(), &tools.SearchNotesRequest{UserId: 1, Query: "nightly"})
	if err != nil || len(res.GetMatches()) != 1 {
		t.Fatalf("%v %v", res, err)
	}
	if got := res.GetMatches()[0].GetSnippet(); got != "The bill is due. Certificates renew \x02nightly\x03 while running." {
		t.Fatalf("snippet = %q", got)
	}
	res, err = srv.SearchNotes(t.Context(), &tools.SearchNotesRequest{UserId: 1, Query: "zebra"})
	if err != nil || !strings.HasSuffix(res.GetMatches()[0].GetSnippet(), "\x02zebra\x03 100% done") {
		t.Fatalf("tail snippet = %v %v", res, err)
	}
}

func TestSearchReturnsTen(t *testing.T) {
	pool := setup(t)
	srv := folio.NewServer(pool, nil)
	for i := range 15 {
		mustCreate(t, pool, 1, "", fmt.Sprint("Note ", i), "walrus")
	}
	if got := strings.Count(searchTitles(t, srv, 1, "walrus", true), "Note"); got != 10 {
		t.Fatalf("%d results, want 10", got)
	}
}

func TestAwkwardTextCanBeSaved(t *testing.T) {
	pool := setup(t)
	var b strings.Builder
	for i := 0; b.Len() < 740_000; i++ {
		for j := range 7 {
			if j == 3 {
				b.WriteByte('-')
				continue
			}
			b.WriteRune(rune(0x4e00 + (i*7919+j*104729+i*i*j)%20000))
		}
		b.WriteByte(' ')
	}
	text := b.String()
	var err error
	if _, err = pool.Exec(t.Context(), `select to_tsvector('english', left($1, 250000))`, text); err == nil {
		t.Fatal("this text fits the index, so it no longer tests the fallback")
	}
	mustCreate(t, pool, 1, "", "Awkward", text+" walrus")
	if got := searchTitles(t, folio.NewServer(pool, nil), 1, "walrus", false); got != "Awkward" {
		t.Fatalf("search = %q", got)
	}
}

func TestServiceRoleHistoryAndSearch(t *testing.T) {
	pool := setup(t)
	h := newHistorian(t, pool, 1, "", "Plan", "one walrus")
	h.save("two walrus", "Claude")
	expire(t, pool, h.id)

	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), `set role tools_service`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.Background(), `reset role`) }()

	for query, want := range map[string]int{
		`select count(*) from tools.search_notes(1, 'walrus')`:                                             1,
		`select count(*) from tools.note_version where noteId = $1`:                                        1,
		`select outcode from tools.restore_note($1, 1, (select max(id) from tools.note_version), 2, null)`: -1,
	} {
		args := []any{h.id}
		if !strings.Contains(query, "$1") {
			args = nil
		}
		var got int
		if err := conn.QueryRow(t.Context(), query, args...).Scan(&got); err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", query, got, err, want)
		}
	}
	for _, query := range []string{
		`delete from tools.note_version`,
		`insert into tools.note_version (noteId, userId, content, size, version, nextVersion) values (1, 1, 'x', 1, 1, 2)`,
		`select tools.add_note_version(1, 1, 'x', 1, 1, 'x')`,
	} {
		if _, err := conn.Exec(t.Context(), query); err == nil {
			t.Errorf("tools_service may run %s", query)
		}
	}
}
