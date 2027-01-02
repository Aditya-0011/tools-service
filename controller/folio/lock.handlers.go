package folio

import (
	"context"
	"log/slog"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
)

func (fs *folioServer) LockNote(ctx context.Context, req *tools.LockNoteRequest) (*tools.LockNoteResponse, error) {
	query := `select outcode, acquired, holderId::text, holderLabel, holderLockedAt, holderExpiresAt, noteVersion from tools.lock_note($1, $2, $3, $4, $5)`

	var (
		outcode   int16
		acquired  *bool
		editorID  *string
		label     *string
		lockedAt  *time.Time
		expiresAt *time.Time
		version   *int32
	)

	err := fs.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetEditorId(),
		req.GetEditorLabel(),
		req.GetTakeOver(),
	).Scan(&outcode, &acquired, &editorID, &label, &lockedAt, &expiresAt, &version)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return &tools.LockNoteResponse{
			Acquired: acquired != nil && *acquired,
			Lock:     lockFrom(editorID, label, lockedAt, expiresAt),
			Version:  *version,
		}, nil
	case 1:
		return nil, faults.ErrNoteNotFound
	case 4:
		return nil, faults.ErrInvalidLock
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) ReleaseNote(ctx context.Context, req *tools.ReleaseNoteRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.release_note($1, $2, $3)`

	var outcode int16

	err := fs.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId(), req.GetEditorId()).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "Note released successfully",
		}, nil
	case 1:
		return nil, faults.ErrNoteNotFound
	default:
		return nil, faults.ErrInternalUpdate
	}
}
