package folio

import (
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"tools/internal/faults"

	"buf.build/go/protovalidate"
	"github.com/Aditya-0011/common/contracts/go/tools"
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
	code, summary, err := scanSummary(fakeRow{values: []any{int16(-1), int32(7), "docs", "Readme", int32(12), int32(3), now, now}})
	if err != nil || code != -1 {
		t.Fatalf("code %d err %v", code, err)
	}
	if summary.GetId() != 7 || summary.GetFolder() != "docs" || summary.GetTitle() != "Readme" || summary.GetSize() != 12 || summary.GetVersion() != 3 {
		t.Fatalf("summary %+v", summary)
	}
	if !summary.GetUpdatedAt().AsTime().Equal(now) {
		t.Fatalf("updated at %v", summary.GetUpdatedAt().AsTime())
	}

	code, summary, err = scanSummary(fakeRow{values: []any{int16(5), nil, nil, nil, nil, nil, nil, nil}})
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
