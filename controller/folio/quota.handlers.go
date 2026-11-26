package folio

import (
	"context"
	"log/slog"
	"tools/internal/faults"

	"github.com/Aditya-0011/common/contracts/go/tools"
)

func (fs *folioServer) GetNoteQuota(ctx context.Context, req *tools.TargetQuotaRequest) (*tools.NoteQuota, error) {
	return fs.quota(ctx, req.GetTargetUserId())
}

func (fs *folioServer) SetNoteQuota(ctx context.Context, req *tools.SetNoteQuotaRequest) (*tools.NoteQuota, error) {
	query := `select outcode from tools.set_note_quota($1, $2, $3)`

	var outcode int16

	err := fs.pool.QueryRow(ctx, query, req.GetTargetUserId(), req.GetMaxNotes(), req.GetMaxBytes()).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.Int("targetUserId", int(req.GetTargetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return fs.quota(ctx, req.GetTargetUserId())
	case 4:
		return nil, faults.ErrInvalidQuota
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) quota(ctx context.Context, userID int32) (*tools.NoteQuota, error) {
	query := `
	select l.maxNotes, l.maxBytes, count(n.id)::int, least(coalesce(sum(n.size), 0), 2147483647)::int
	from tools.note_limits($1) l
	left join tools.note n on n.userId = $1
	group by l.maxNotes, l.maxBytes
	`

	var quota tools.NoteQuota

	err := fs.pool.QueryRow(ctx, query, userID).Scan(&quota.MaxNotes, &quota.MaxBytes, &quota.UsedNotes, &quota.UsedBytes)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("targetUserId", int(userID)),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &quota, nil
}
