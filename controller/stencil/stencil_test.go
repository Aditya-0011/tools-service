package stencil

import (
	"errors"
	"strings"
	"testing"
	"time"

	"tools/internal/faults"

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
		case **string:
			if v, ok := r.values[i].(string); ok {
				*d = &v
			}
		case **bool:
			if v, ok := r.values[i].(bool); ok {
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

func TestScanPattern(t *testing.T) {
	now := time.Now()
	code, pattern, err := scanPattern(fakeRow{values: []any{int16(-1), int32(3), "Insert", "  ('$0'),", "\t", true, false, now}})
	if err != nil || code != -1 {
		t.Fatalf("code %d err %v", code, err)
	}
	if pattern.GetId() != 3 || pattern.GetTitle() != "Insert" || pattern.GetPattern() != "  ('$0')," || pattern.GetDelimiter() != "\t" || !pattern.GetHasHeader() || pattern.GetTrim() {
		t.Fatalf("pattern %+v", pattern)
	}
	if !pattern.GetUpdatedAt().AsTime().Equal(now) {
		t.Fatalf("updated at %v", pattern.GetUpdatedAt().AsTime())
	}

	code, pattern, err = scanPattern(fakeRow{values: []any{int16(6), nil, nil, nil, nil, nil, nil, nil}})
	if err != nil || code != 6 || pattern != nil {
		t.Fatalf("failed outcode: code %d pattern %v err %v", code, pattern, err)
	}

	scanErr := errors.New("boom")
	if _, _, err := scanPattern(fakeRow{err: scanErr}); !errors.Is(err, scanErr) {
		t.Fatalf("scan error not returned: %v", err)
	}
}

func TestSaveError(t *testing.T) {
	tests := []struct {
		outcode int16
		create  bool
		code    codes.Code
		want    error
	}{
		{-1, true, codes.OK, nil},
		{0, true, codes.AlreadyExists, faults.ErrPatternExists},
		{1, false, codes.NotFound, faults.ErrPatternNotFound},
		{4, true, codes.InvalidArgument, faults.ErrInvalidPattern},
		{6, true, codes.FailedPrecondition, faults.ErrPatternLimit},
		{2, true, codes.Internal, faults.ErrInternalCreate},
		{2, false, codes.Internal, faults.ErrInternalUpdate},
	}
	for _, tt := range tests {
		err := saveError(tt.outcode, tt.create)
		if !errors.Is(err, tt.want) || status.Code(err) != tt.code {
			t.Fatalf("outcode %d create %v: got %v", tt.outcode, tt.create, err)
		}
	}
	if msg := status.Convert(faults.ErrPatternLimit).Message(); msg != "You can save up to 200 patterns." {
		t.Fatalf("limit message %q", msg)
	}
	if msg := status.Convert(faults.ErrPatternExists).Message(); msg != "A pattern with this title already exists." {
		t.Fatalf("exists message %q", msg)
	}
}

func TestRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		msg   proto.Message
		valid bool
	}{
		{"create", &tools.SavePatternRequest{UserId: 1, Title: "Insert", Pattern: "$0", Delimiter: ","}, true},
		{"update", &tools.SavePatternRequest{UserId: 1, Id: 4, Title: "Insert", Pattern: "$0", Delimiter: " "}, true},
		{"tab delimiter", &tools.SavePatternRequest{UserId: 1, Title: "t", Pattern: "$0", Delimiter: "\t"}, true},
		{"negative id", &tools.SavePatternRequest{UserId: 1, Id: -1, Title: "t", Pattern: "$0", Delimiter: ","}, false},
		{"empty title", &tools.SavePatternRequest{UserId: 1, Pattern: "$0", Delimiter: ","}, false},
		{"long title", &tools.SavePatternRequest{UserId: 1, Title: strings.Repeat("t", 101), Pattern: "$0", Delimiter: ","}, false},
		{"empty pattern", &tools.SavePatternRequest{UserId: 1, Title: "t", Delimiter: ","}, false},
		{"oversized pattern", &tools.SavePatternRequest{UserId: 1, Title: "t", Pattern: strings.Repeat("é", 10001), Delimiter: ","}, false},
		{"empty delimiter", &tools.SavePatternRequest{UserId: 1, Title: "t", Pattern: "$0"}, false},
		{"long delimiter", &tools.SavePatternRequest{UserId: 1, Title: "t", Pattern: "$0", Delimiter: "123456789"}, false},
		{"delete", &tools.DeleteRequest{UserId: 1, Id: 1}, true},
		{"delete without id", &tools.DeleteRequest{UserId: 1}, false},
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
