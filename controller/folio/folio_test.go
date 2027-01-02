package folio

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"tools/internal/faults"
	"tools/internal/publish"

	"buf.build/go/protovalidate"
	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type fakeRow struct {
	values []any
	err    error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, d := range dest {
		switch d := d.(type) {
		case *int16:
			*d = r.values[i].(int16)
		case **int32:
			if v, ok := r.values[i].(int32); ok {
				*d = &v
			}
		case **bool:
			if v, ok := r.values[i].(bool); ok {
				*d = &v
			}
		case **string:
			if v, ok := r.values[i].(string); ok {
				*d = &v
			}
		case **time.Time:
			if v, ok := r.values[i].(time.Time); ok {
				*d = &v
			}
		}
	}
	return nil
}

func TestScanSummary(t *testing.T) {
	now := time.Now()
	code, summary, err := scanSummary(fakeRow{values: []any{int16(-1), int32(7), "docs", "Readme", int32(12), int32(3), now, now, true}})
	if err != nil || code != -1 {
		t.Fatalf("code %d err %v", code, err)
	}
	if summary.GetId() != 7 || summary.GetFolder() != "docs" || summary.GetTitle() != "Readme" || summary.GetSize() != 12 || summary.GetVersion() != 3 || !summary.GetEncrypted() {
		t.Fatalf("summary %+v", summary)
	}
	if !summary.GetUpdatedAt().AsTime().Equal(now) {
		t.Fatalf("updated at %v", summary.GetUpdatedAt().AsTime())
	}

	code, summary, err = scanSummary(fakeRow{values: []any{int16(5), nil, nil, nil, nil, nil, nil, nil, nil}})
	if err != nil || code != 5 || summary != nil {
		t.Fatalf("failed outcode: code %d summary %v err %v", code, summary, err)
	}

	scanErr := errors.New("boom")
	if _, _, err := scanSummary(fakeRow{err: scanErr}); !errors.Is(err, scanErr) {
		t.Fatalf("scan error not returned: %v", err)
	}
}

func TestLockFrom(t *testing.T) {
	if lockFrom(nil, nil, nil, nil) != nil {
		t.Fatal("lock without holder")
	}
	id := uuid.NewV7().String()
	label := "Firefox"
	at := time.Now()
	expires := at.Add(2 * time.Minute)
	lock := lockFrom(&id, &label, &at, &expires)
	if lock.GetEditorId() != id || lock.GetEditorLabel() != label || !lock.GetExpiresAt().AsTime().Equal(expires) || !lock.GetLockedAt().AsTime().Equal(at) {
		t.Fatalf("lock %+v", lock)
	}
}

func TestClashError(t *testing.T) {
	folder, title := "work/notes", "Plan"
	err := clashError(&folder, &title)
	if status.Code(err) != codes.AlreadyExists || !strings.Contains(status.Convert(err).Message(), `"work/notes/Plan"`) {
		t.Fatalf("clash error %v", err)
	}
	root := ""
	if msg := status.Convert(clashError(&root, &title)).Message(); !strings.Contains(msg, `"Plan"`) {
		t.Fatalf("root clash message %q", msg)
	}
	if !errors.Is(clashError(nil, nil), faults.ErrFolderClash) {
		t.Fatal("missing clash should fall back to the generic error")
	}
}

func TestRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	editor := uuid.NewV7().String()

	tests := []struct {
		name  string
		msg   proto.Message
		valid bool
	}{
		{"root note", &tools.CreateNoteRequest{UserId: 1, Title: "Note"}, true},
		{"nested note", &tools.CreateNoteRequest{UserId: 1, Folder: "Work/Café (2026)", Title: "Plan"}, true},
		{"empty title", &tools.CreateNoteRequest{UserId: 1, Title: ""}, false},
		{"slash in title", &tools.CreateNoteRequest{UserId: 1, Title: "a/b"}, false},
		{"empty segment", &tools.CreateNoteRequest{UserId: 1, Folder: "a//b", Title: "x"}, false},
		{"eleven segments", &tools.CreateNoteRequest{UserId: 1, Folder: "a/b/c/d/e/f/g/h/i/j/k", Title: "x"}, false},
		{"oversized content", &tools.CreateNoteRequest{UserId: 1, Title: "x", Content: strings.Repeat("x", 1048577)}, false},
		{"save", &tools.SaveNoteRequest{UserId: 1, Id: 1, EditorId: editor, Version: 1}, true},
		{"save without editor", &tools.SaveNoteRequest{UserId: 1, Id: 1, Version: 1}, false},
		{"save with bad editor", &tools.SaveNoteRequest{UserId: 1, Id: 1, EditorId: "tab-1", Version: 1}, false},
		{"rename without editor", &tools.RenameNoteRequest{UserId: 1, Id: 1, Title: "x"}, true},
		{"move to root", &tools.MoveFolderRequest{UserId: 1, FromFolder: "a", ToFolder: ""}, true},
		{"move root", &tools.MoveFolderRequest{UserId: 1, FromFolder: "", ToFolder: "a"}, false},
		{"delete root folder", &tools.DeleteFolderRequest{UserId: 1, Folder: ""}, false},
		{"long label", &tools.LockNoteRequest{UserId: 1, Id: 1, EditorId: editor, EditorLabel: strings.Repeat("l", 61)}, false},
		{"quota", &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 2, MaxNotes: 10, MaxBytes: 1048576}, true},
		{"quota too small", &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 2, MaxNotes: 10, MaxBytes: 1024}, false},
		{"quota with published", &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 2, MaxNotes: 10, MaxBytes: 1048576, MaxPublished: proto.Int32(0)}, true},
		{"quota published too high", &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 2, MaxNotes: 10, MaxBytes: 1048576, MaxPublished: proto.Int32(1001)}, false},
		{"quota published negative", &tools.SetNoteQuotaRequest{UserId: 1, TargetUserId: 2, MaxNotes: 10, MaxBytes: 1048576, MaxPublished: proto.Int32(-1)}, false},
		{"publish", &tools.PublishNoteRequest{UserId: 1, Id: 1}, true},
		{"publish without id", &tools.PublishNoteRequest{UserId: 1}, false},
		{"unpublish without user", &tools.UnpublishNoteRequest{Id: 1}, false},
		{"admin list", &tools.TargetPublishedRequest{UserId: 1, TargetUserId: 2}, true},
		{"admin list without target", &tools.TargetPublishedRequest{UserId: 1}, false},
		{"admin unpublish", &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 2, Id: 3}, true},
		{"admin unpublish without id", &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 2}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validator.Validate(tt.msg)
			if (err == nil) != tt.valid {
				t.Fatalf("valid %v, got error %v", tt.valid, err)
			}
		})
	}
}

func TestOutcodeStatus(t *testing.T) {
	summary := &tools.NoteSummary{Id: 1}
	tests := []struct {
		name    string
		outcode int16
		result  func(int16) (proto.Message, error)
		want    codes.Code
		err     error
	}{
		{"create ok", -1, wrapSummary(createResult, summary), codes.OK, nil},
		{"create no vault", 10, wrapSummary(createResult, summary), codes.FailedPrecondition, faults.ErrNoVault},
		{"create bad ciphertext", 11, wrapSummary(createResult, summary), codes.InvalidArgument, faults.ErrInvalidEncrypted},
		{"create exists", 0, wrapSummary(createResult, summary), codes.AlreadyExists, faults.ErrNoteExists},
		{"create unknown", 2, wrapSummary(createResult, summary), codes.Internal, faults.ErrInternalCreate},
		{"save ok", -1, wrapSummary(saveResult, summary), codes.OK, nil},
		{"save no vault", 10, wrapSummary(saveResult, summary), codes.FailedPrecondition, faults.ErrNoVault},
		{"save bad ciphertext", 11, wrapSummary(saveResult, summary), codes.InvalidArgument, faults.ErrInvalidEncrypted},
		{"save version conflict", 5, wrapSummary(saveResult, summary), codes.Aborted, faults.ErrVersionConflict},
		{"save encrypt published", 12, wrapSummary(saveResult, summary), codes.FailedPrecondition, faults.ErrUnpublishFirst},
		{"save unknown", 2, wrapSummary(saveResult, summary), codes.Internal, faults.ErrInternalUpdate},
		{"setup ok", -1, wrapSimple(setupVaultResult), codes.OK, nil},
		{"setup exists", 0, wrapSimple(setupVaultResult), codes.AlreadyExists, faults.ErrVaultExists},
		{"setup invalid", 4, wrapSimple(setupVaultResult), codes.InvalidArgument, faults.ErrInvalidVault},
		{"setup unknown", 2, wrapSimple(setupVaultResult), codes.Internal, faults.ErrInternalCreate},
		{"update ok", -1, wrapSimple(updateVaultResult), codes.OK, nil},
		{"update version mismatch", 0, wrapSimple(updateVaultResult), codes.Aborted, faults.ErrVaultConflict},
		{"update no vault", 1, wrapSimple(updateVaultResult), codes.NotFound, faults.ErrVaultNotFound},
		{"update invalid", 4, wrapSimple(updateVaultResult), codes.InvalidArgument, faults.ErrInvalidVault},
		{"update unknown", 2, wrapSimple(updateVaultResult), codes.Internal, faults.ErrInternalUpdate},
		{"reset ok", -1, wrapSimple(resetVaultResult), codes.OK, nil},
		{"reset no vault", 1, wrapSimple(resetVaultResult), codes.NotFound, faults.ErrVaultNotFound},
		{"reset locked", 3, wrapSimple(resetVaultResult), codes.FailedPrecondition, faults.ErrVaultLocked},
		{"reset unknown", 2, wrapSimple(resetVaultResult), codes.Internal, faults.ErrInternalDelete},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := tt.result(tt.outcode)
			if status.Code(err) != tt.want {
				t.Fatalf("code %v, want %v (%v)", status.Code(err), tt.want, err)
			}
			if tt.err != nil && !errors.Is(err, tt.err) {
				t.Fatalf("error %v, want %v", err, tt.err)
			}
			if (err == nil) != (res != nil) {
				t.Fatalf("result %v with error %v", res, err)
			}
		})
	}
}

func wrapSummary(fn func(int16, *tools.NoteSummary) (*tools.NoteSummary, error), summary *tools.NoteSummary) func(int16) (proto.Message, error) {
	return func(outcode int16) (proto.Message, error) {
		res, err := fn(outcode, summary)
		if res == nil {
			return nil, err
		}
		return res, err
	}
}

func wrapSimple(fn func(int16) (*tools.SimpleResponse, error)) func(int16) (proto.Message, error) {
	return func(outcode int16) (proto.Message, error) {
		res, err := fn(outcode)
		if res == nil {
			return nil, err
		}
		return res, err
	}
}

func TestVaultValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}
	salt := strings.Repeat("A", 22)
	key := strings.Repeat("k", 60)
	setup := func(edit func(*tools.SetupNoteVaultRequest)) *tools.SetupNoteVaultRequest {
		req := &tools.SetupNoteVaultRequest{UserId: 1, KdfSalt: salt, KdfIterations: 600000, WrappedKey: key, RecoverySalt: salt, RecoveryIterations: 100000, RecoveryWrappedKey: key}
		edit(req)
		return req
	}
	update := func(edit func(*tools.UpdateNoteVaultRequest)) *tools.UpdateNoteVaultRequest {
		req := &tools.UpdateNoteVaultRequest{UserId: 1, Version: 1, KdfSalt: salt, KdfIterations: 600000, WrappedKey: key}
		edit(req)
		return req
	}
	bad := "bad+salt/" + strings.Repeat("A", 13)
	tests := []struct {
		name  string
		msg   proto.Message
		valid bool
	}{
		{"setup", setup(func(*tools.SetupNoteVaultRequest) {}), true},
		{"setup short salt", setup(func(r *tools.SetupNoteVaultRequest) { r.KdfSalt = "abc" }), false},
		{"setup non base64url salt", setup(func(r *tools.SetupNoteVaultRequest) { r.RecoverySalt = bad }), false},
		{"setup short key", setup(func(r *tools.SetupNoteVaultRequest) { r.WrappedKey = strings.Repeat("k", 39) }), false},
		{"setup long key", setup(func(r *tools.SetupNoteVaultRequest) { r.RecoveryWrappedKey = strings.Repeat("k", 129) }), false},
		{"setup low iterations", setup(func(r *tools.SetupNoteVaultRequest) { r.KdfIterations = 99999 }), false},
		{"setup low recovery iterations", setup(func(r *tools.SetupNoteVaultRequest) { r.RecoveryIterations = 9999 }), false},
		{"setup high iterations", setup(func(r *tools.SetupNoteVaultRequest) { r.KdfIterations = 10000001 }), false},
		{"update keeps recovery", update(func(*tools.UpdateNoteVaultRequest) {}), true},
		{"update with recovery", update(func(r *tools.UpdateNoteVaultRequest) {
			r.RecoverySalt, r.RecoveryIterations, r.RecoveryWrappedKey = proto.String(salt), proto.Int32(100000), proto.String(key)
		}), true},
		{"update bad recovery salt", update(func(r *tools.UpdateNoteVaultRequest) { r.RecoverySalt = proto.String("x") }), false},
		{"update without version", update(func(r *tools.UpdateNoteVaultRequest) { r.Version = 0 }), false},
		{"update without user", update(func(r *tools.UpdateNoteVaultRequest) { r.UserId = 0 }), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validator.Validate(tt.msg)
			if (err == nil) != tt.valid {
				t.Fatalf("valid %v, got error %v", tt.valid, err)
			}
		})
	}
}

func TestPublishingDisabledWithoutDatabase(t *testing.T) {
	server := NewServer(nil, publish.New(publish.Config{}))
	ctx := context.Background()
	_, err := server.PublishNote(ctx, &tools.PublishNoteRequest{UserId: 1, Id: 1})
	if status.Code(err) != codes.Unavailable || status.Convert(err).Message() != "Publishing isn't configured" {
		t.Fatalf("publish %v", err)
	}
	_, err = server.UnpublishNote(ctx, &tools.UnpublishNoteRequest{UserId: 1, Id: 1})
	if !errors.Is(err, faults.ErrPublishDisabled) {
		t.Fatalf("unpublish %v", err)
	}
	_, err = server.AdminUnpublishNote(ctx, &tools.AdminUnpublishRequest{UserId: 1, TargetUserId: 2, Id: 1})
	if !errors.Is(err, faults.ErrPublishDisabled) {
		t.Fatalf("admin unpublish %v", err)
	}
}

func TestPublishStatusCodes(t *testing.T) {
	tests := []struct {
		err  error
		code codes.Code
		msg  string
	}{
		{faults.ErrPublishEncrypted, codes.FailedPrecondition, "Remove encryption before publishing"},
		{faults.ErrPublishLimit, codes.ResourceExhausted, "Publish limit reached"},
		{faults.ErrUnpublishFirst, codes.FailedPrecondition, "Unpublish this note before encrypting it"},
		{faults.ErrStorage, codes.Unavailable, "Couldn't reach storage, try again"},
		{faults.ErrPublishDisabled, codes.Unavailable, "Publishing isn't configured"},
		{faults.ErrNotPublished, codes.NotFound, "This note isn't published"},
	}
	for _, tt := range tests {
		if status.Code(tt.err) != tt.code || status.Convert(tt.err).Message() != tt.msg {
			t.Errorf("%v, want %v %q", tt.err, tt.code, tt.msg)
		}
	}
}

func TestPublicIDsAreRandomV4(t *testing.T) {
	seen := map[string]bool{}
	for range 64 {
		id := uuid.NewV4().String()
		if len(id) != 36 || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) || id != strings.ToLower(id) || seen[id] {
			t.Fatalf("public id %q", id)
		}
		seen[id] = true
	}
}
