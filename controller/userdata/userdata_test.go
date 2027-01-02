package userdata

import (
	"errors"
	"testing"

	"tools/internal/faults"

	"buf.build/go/protovalidate"
	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestPurgeResult(t *testing.T) {
	res, err := purgeResult(-1)
	if err != nil || res.GetMessage() == "" {
		t.Fatalf("success: res %v err %v", res, err)
	}
	for _, outcode := range []int16{2, 0, 1} {
		res, err := purgeResult(outcode)
		if res != nil || !errors.Is(err, faults.ErrInternalDelete) || status.Code(err) != codes.Internal {
			t.Fatalf("outcode %d: res %v err %v", outcode, res, err)
		}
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
		{"purge", &tools.PurgeUserRequest{UserId: 1, TargetUserId: 10}, true},
		{"purge without target", &tools.PurgeUserRequest{UserId: 1}, false},
		{"purge negative target", &tools.PurgeUserRequest{UserId: 1, TargetUserId: -1}, false},
		{"purge without caller", &tools.PurgeUserRequest{TargetUserId: 10}, false},
		{"list", &tools.ListUserIdsRequest{UserId: 1}, true},
		{"list without caller", &tools.ListUserIdsRequest{}, false},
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
