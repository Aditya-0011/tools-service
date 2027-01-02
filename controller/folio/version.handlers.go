package folio

import (
	"context"
	"errors"
	"log/slog"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (fs *folioServer) ListNoteVersions(ctx context.Context, req *tools.ListNoteVersionsRequest) (*tools.ListNoteVersionsResponse, error) {
	query := `
	select nv.id, nv.version, nv.size, coalesce(nv.source, ''), nv.source is null, nv.createdAt
	from tools.note_version nv
	where nv.noteId = $1 and nv.userId = $2 and nv.createdAt > now() - interval '30 days'
	order by nv.id desc
	`

	rows, err := fs.pool.Query(ctx, query, req.GetId(), req.GetUserId())
	if err != nil {
		return nil, versionsFailed(ctx, req.GetUserId(), req.GetId(), err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*tools.NoteVersion, error) {
		var (
			version   tools.NoteVersion
			createdAt time.Time
		)
		if err := row.Scan(&version.Id, &version.Version, &version.Size, &version.Source, &version.Restore, &createdAt); err != nil {
			return nil, err
		}
		version.CreatedAt = timestamppb.New(createdAt)
		return &version, nil
	})
	if err != nil {
		return nil, versionsFailed(ctx, req.GetUserId(), req.GetId(), err)
	}

	return &tools.ListNoteVersionsResponse{Versions: versions}, nil
}

func (fs *folioServer) GetNoteVersion(ctx context.Context, req *tools.GetNoteVersionRequest) (*tools.GetNoteVersionResponse, error) {
	query := `
	select nv.id, nv.version, nv.size, coalesce(nv.source, ''), nv.source is null, nv.createdAt, nv.content
	from tools.note_version nv
	where nv.id = $1 and nv.noteId = $2 and nv.userId = $3 and nv.createdAt > now() - interval '30 days'
	`

	var (
		version   tools.NoteVersion
		createdAt time.Time
		content   string
	)
	err := fs.pool.QueryRow(ctx, query, req.GetVersionId(), req.GetId(), req.GetUserId()).Scan(
		&version.Id, &version.Version, &version.Size, &version.Source, &version.Restore, &createdAt, &content,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, faults.ErrVersionNotFound
	}
	if err != nil {
		return nil, versionsFailed(ctx, req.GetUserId(), req.GetId(), err)
	}
	version.CreatedAt = timestamppb.New(createdAt)

	return &tools.GetNoteVersionResponse{Summary: &version, Content: content}, nil
}

func (fs *folioServer) RestoreNoteVersion(ctx context.Context, req *tools.RestoreNoteVersionRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted from tools.restore_note($1, $2, $3, $4, $5)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetVersionId(),
		req.GetVersion(),
		req.EditorId,
	))
	if err != nil {
		_ = versionsFailed(ctx, req.GetUserId(), req.GetId(), err)
		return nil, faults.ErrInternalUpdate
	}

	res, err := restoreResult(outcode, summary)
	if err != nil {
		return nil, err
	}
	fs.fillPublished(ctx, res)
	return res, nil
}

func restoreResult(outcode int16, summary *tools.NoteSummary) (*tools.NoteSummary, error) {
	switch outcode {
	case -1:
		return summary, nil
	case 1:
		return nil, faults.ErrNoteNotFound
	case 3:
		return nil, faults.ErrNoteLocked
	case 5:
		return nil, faults.ErrVersionConflict
	case 7:
		return nil, faults.ErrStorageLimit
	case 13:
		return nil, faults.ErrVersionNotFound
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func versionsFailed(ctx context.Context, userID, noteID int32, err error) error {
	slog.LogAttrs(ctx, slog.LevelError, "error reading note versions",
		slog.Int("noteId", int(noteID)),
		slog.Int("userId", int(userID)),
		slog.String("error", err.Error()),
	)
	return faults.ErrInternal
}
