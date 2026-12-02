//go:build integration

package db

import (
	"context"
	"slices"
	"strings"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	vaultSalt    = strings.Repeat("S", 22)
	vaultKey     = strings.Repeat("K", 60)
	recoverySalt = strings.Repeat("R", 22)
	recoveryKey  = strings.Repeat("Q", 60)
)

type vaultRow struct {
	salt, key, recoverySalt, recoveryKey string
	iterations, recoveryIterations       int32
	version                              int32
}

func getVault(t *testing.T, pool *pgxpool.Pool, userID int32) *vaultRow {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`select kdfSalt, kdfIterations, wrappedKey, recoverySalt, recoveryIterations, recoveryWrappedKey, version from tools.get_note_vault($1)`, userID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		return nil
	}
	var v vaultRow
	if err := rows.Scan(&v.salt, &v.iterations, &v.key, &v.recoverySalt, &v.recoveryIterations, &v.recoveryKey, &v.version); err != nil {
		t.Fatal(err)
	}
	return &v
}

func setupVault(t *testing.T, pool *pgxpool.Pool, userID int32) int16 {
	t.Helper()
	return outcode(t, pool, `select outcode from tools.setup_note_vault($1, $2, 600000, $3, $4, 100000, $5)`,
		userID, vaultSalt, vaultKey, recoverySalt, recoveryKey)
}

func createEncrypted(t *testing.T, pool *pgxpool.Pool, userID int32, folder, title, content string, encrypted bool) (int32, int16) {
	t.Helper()
	var id *int32
	var code int16
	err := pool.QueryRow(context.Background(),
		`select noteId, outcode from tools.create_note($1, $2, $3, $4, $5)`, userID, folder, title, content, encrypted,
	).Scan(&id, &code)
	if err != nil {
		t.Fatal(err)
	}
	if id == nil {
		return 0, code
	}
	return *id, code
}

func saveEncrypted(t *testing.T, pool *pgxpool.Pool, id, userID int32, editor uuid.UUID, version int32, content string, encrypted bool) (int16, *bool) {
	t.Helper()
	var code int16
	var flag *bool
	err := pool.QueryRow(context.Background(),
		`select outcode, noteEncrypted from tools.save_note($1, $2, $3, $4, $5, $6)`, id, userID, editor.String(), version, content, encrypted,
	).Scan(&code, &flag)
	if err != nil {
		t.Fatal(err)
	}
	return code, flag
}

func noteEncrypted(t *testing.T, pool *pgxpool.Pool, id int32) bool {
	t.Helper()
	var flag bool
	if err := pool.QueryRow(context.Background(), `select encrypted from tools.note where id = $1`, id).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	return flag
}

func TestNoteVaultSetup(t *testing.T) {
	pool := setup(t)

	if getVault(t, pool, 10) != nil {
		t.Fatal("vault before setup")
	}
	if code := setupVault(t, pool, 10); code != -1 {
		t.Fatalf("setup: %d", code)
	}
	if code := setupVault(t, pool, 10); code != 0 {
		t.Fatalf("setup twice: %d, want 0", code)
	}
	v := getVault(t, pool, 10)
	if v == nil || v.salt != vaultSalt || v.key != vaultKey || v.iterations != 600000 || v.recoverySalt != recoverySalt || v.recoveryKey != recoveryKey || v.recoveryIterations != 100000 || v.version != 1 {
		t.Fatalf("vault %+v", v)
	}
	if code := outcode(t, pool, `select outcode from tools.setup_note_vault(11, 'short', 600000, $1, $2, 100000, $3)`, vaultKey, recoverySalt, recoveryKey); code != 4 {
		t.Fatalf("bad salt: %d", code)
	}
	if code := outcode(t, pool, `select outcode from tools.setup_note_vault(11, $1, 99999, $2, $3, 100000, $4)`, vaultSalt, vaultKey, recoverySalt, recoveryKey); code != 4 {
		t.Fatalf("low iterations: %d", code)
	}
	if getVault(t, pool, 11) != nil {
		t.Fatal("invalid setup stored a vault")
	}
}

func TestNoteVaultUpdate(t *testing.T) {
	pool := setup(t)
	newSalt, newKey := strings.Repeat("n", 22), strings.Repeat("w", 80)

	if code := outcode(t, pool, `select outcode from tools.update_note_vault(10, 1, $1, 700000, $2, null, null, null)`, newSalt, newKey); code != 1 {
		t.Fatalf("update without vault: %d, want 1", code)
	}
	setupVault(t, pool, 10)

	if code := outcode(t, pool, `select outcode from tools.update_note_vault(10, 2, $1, 700000, $2, null, null, null)`, newSalt, newKey); code != 0 {
		t.Fatalf("wrong version: %d, want 0", code)
	}
	if v := getVault(t, pool, 10); v.version != 1 || v.salt != vaultSalt {
		t.Fatalf("mismatch changed the vault: %+v", v)
	}

	if code := outcode(t, pool, `select outcode from tools.update_note_vault(10, 1, $1, 700000, $2, null, null, null)`, newSalt, newKey); code != -1 {
		t.Fatalf("right version: %d", code)
	}
	v := getVault(t, pool, 10)
	if v.version != 2 || v.salt != newSalt || v.key != newKey || v.iterations != 700000 {
		t.Fatalf("after update %+v", v)
	}
	if v.recoverySalt != recoverySalt || v.recoveryKey != recoveryKey || v.recoveryIterations != 100000 {
		t.Fatalf("null recovery fields did not keep the recovery wrap: %+v", v)
	}

	otherSalt, otherKey := strings.Repeat("o", 22), strings.Repeat("p", 70)
	if code := outcode(t, pool, `select outcode from tools.update_note_vault(10, 2, $1, 700000, $2, $3, 200000, $4)`, newSalt, newKey, otherSalt, otherKey); code != -1 {
		t.Fatalf("update with recovery: %d", code)
	}
	v = getVault(t, pool, 10)
	if v.version != 3 || v.recoverySalt != otherSalt || v.recoveryKey != otherKey || v.recoveryIterations != 200000 {
		t.Fatalf("recovery not replaced: %+v", v)
	}

	if code := outcode(t, pool, `select outcode from tools.update_note_vault(10, 3, $1, 700000, $2, $3, null, null)`, newSalt, newKey, otherSalt); code != 4 {
		t.Fatalf("partial recovery: %d, want 4", code)
	}
}

func TestEncryptedNotes(t *testing.T) {
	pool := setup(t)
	editor := uuid.NewV7()

	if _, code := createEncrypted(t, pool, 10, "", "secret", "fv1.abc", true); code != 10 {
		t.Fatalf("create encrypted without vault: %d, want 10", code)
	}
	plain := mustCreate(t, pool, 10, "", "plain", "hello")
	if noteEncrypted(t, pool, plain) {
		t.Fatal("default create is encrypted")
	}
	lock(t, pool, plain, 10, editor, false)
	if code, _ := saveEncrypted(t, pool, plain, 10, editor, 1, "fv1.abc", true); code != 10 {
		t.Fatalf("save encrypted without vault: %d, want 10", code)
	}

	setupVault(t, pool, 10)
	if code, _ := saveEncrypted(t, pool, plain, 10, editor, 1, "hello again", true); code != 11 {
		t.Fatalf("save encrypted with plain content: %d, want 11", code)
	}
	if _, code := createEncrypted(t, pool, 10, "", "secret", "", true); code != 11 {
		t.Fatalf("create encrypted with empty content: %d, want 11", code)
	}

	code, flag := saveEncrypted(t, pool, plain, 10, editor, 1, "fv1.cipher", true)
	if code != -1 || flag == nil || !*flag {
		t.Fatalf("save encrypted: %d %v", code, flag)
	}
	var content string
	var encrypted bool
	if err := pool.QueryRow(context.Background(), `select content, encrypted from tools.note where id = $1`, plain).Scan(&content, &encrypted); err != nil {
		t.Fatal(err)
	}
	if content != "fv1.cipher" || !encrypted {
		t.Fatalf("stored %q %v", content, encrypted)
	}

	code, flag = saveEncrypted(t, pool, plain, 10, editor, 2, "decrypted again", false)
	if code != -1 || flag == nil || *flag || noteEncrypted(t, pool, plain) {
		t.Fatalf("remove encryption: %d %v", code, flag)
	}

	id, code := createEncrypted(t, pool, 10, "vault", "secret", "fv1.xyz", true)
	if code != -1 || !noteEncrypted(t, pool, id) {
		t.Fatalf("create encrypted: %d", code)
	}
	var renamed bool
	if err := pool.QueryRow(context.Background(), `select noteEncrypted from tools.rename_note($1, 10, 'vault', 'renamed', null)`, id).Scan(&renamed); err != nil || !renamed {
		t.Fatalf("rename keeps the flag: %v %v", renamed, err)
	}
	if code, _ := save(t, pool, plain, 10, editor, 3, "legacy five-argument call"); code != -1 || noteEncrypted(t, pool, plain) {
		t.Fatalf("five-argument save: %d", code)
	}
}

func TestResetNoteVault(t *testing.T) {
	pool := setup(t)
	mine, other := uuid.NewV7(), uuid.NewV7()

	if code := outcode(t, pool, `select outcode from tools.reset_note_vault(10)`); code != 1 {
		t.Fatalf("reset without vault: %d, want 1", code)
	}
	setupVault(t, pool, 10)
	setupVault(t, pool, 11)
	secret, _ := createEncrypted(t, pool, 10, "", "secret", "fv1.a", true)
	createEncrypted(t, pool, 10, "deep/er", "secret two", "fv1.b", true)
	plain := mustCreate(t, pool, 10, "", "plain", "keep")
	otherUser, _ := createEncrypted(t, pool, 11, "", "secret", "fv1.c", true)

	lock(t, pool, plain, 10, mine, false)
	lock(t, pool, secret, 10, other, false)
	if code := outcode(t, pool, `select outcode from tools.reset_note_vault(10)`); code != 3 {
		t.Fatalf("reset with a locked encrypted note: %d, want 3", code)
	}
	if getVault(t, pool, 10) == nil || count(t, pool, `select count(*) from tools.note where userId = 10`) != 3 {
		t.Fatal("refused reset deleted something")
	}

	expire(t, pool, secret)
	if code := outcode(t, pool, `select outcode from tools.reset_note_vault(10)`); code != -1 {
		t.Fatalf("reset: %d", code)
	}
	if getVault(t, pool, 10) != nil {
		t.Fatal("vault survived reset")
	}
	if n := count(t, pool, `select count(*) from tools.note where userId = 10 and encrypted`); n != 0 {
		t.Fatalf("%d encrypted notes left", n)
	}
	if n := count(t, pool, `select count(*) from tools.note where id = $1`, plain); n != 1 {
		t.Fatal("plain note deleted")
	}
	if getVault(t, pool, 11) == nil || count(t, pool, `select count(*) from tools.note where id = $1`, otherUser) != 1 {
		t.Fatal("reset touched another user")
	}
	if code := outcode(t, pool, `select outcode from tools.reset_note_vault(10)`); code != 1 {
		t.Fatalf("reset twice: %d, want 1", code)
	}
}

func TestNoteVaultUserData(t *testing.T) {
	pool := setup(t)
	setupVault(t, pool, 20)
	mustCreate(t, pool, 21, "", "note", "x")

	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{20, 21}) {
		t.Fatalf("list_user_ids %v", ids)
	}
	if code := outcode(t, pool, `select outcode from tools.delete_user_data(20)`); code != -1 {
		t.Fatalf("purge: %d", code)
	}
	if n := count(t, pool, `select count(*) from tools.note_vault where userId = 20`); n != 0 {
		t.Fatal("vault survived purge")
	}
	if ids := listUserIDs(t, pool); !slices.Equal(ids, []int32{21}) {
		t.Fatalf("after purge %v", ids)
	}
}

func TestServiceRoleCannotWriteVault(t *testing.T) {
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
	if err := tx.QueryRow(ctx, `select outcode from tools.setup_note_vault(1, $1, 600000, $2, $3, 100000, $4)`,
		vaultSalt, vaultKey, recoverySalt, recoveryKey).Scan(&code); err != nil || code != -1 {
		t.Fatalf("procedure as tools_service: code %d err %v", code, err)
	}
	var version int32
	if err := tx.QueryRow(ctx, `select version from tools.get_note_vault(1)`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("get as tools_service: %d %v", version, err)
	}
	if _, err := tx.Exec(ctx, `savepoint s`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update tools.note_vault set version = 9`); err == nil {
		t.Fatal("tools_service could update tools.note_vault directly")
	}
}
