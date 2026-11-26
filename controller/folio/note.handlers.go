package folio

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (fs *folioServer) ListNotes(ctx context.Context, req *tools.SimpleRequest) (*tools.ListNotesResponse, error) {
	query := `select id, folder, title, size, version, createdAt, updatedAt from tools.note where userId = $1 order by lower(folder), lower(title), id`

	rows, err := fs.pool.Query(ctx, query, req.GetUserId())
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	resNotes := make([]*tools.NoteSummary, 0, 64)
	var usedBytes int64

	for rows.Next() {
		var (
			id        int32
			folder    string
			title     string
			size      int32
			version   int32
			createdAt time.Time
			updatedAt time.Time
		)
		if err := rows.Scan(&id, &folder, &title, &size, &version, &createdAt, &updatedAt); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(req.GetUserId())),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		usedBytes += int64(size)
		resNotes = append(resNotes, &tools.NoteSummary{
			Id:        id,
			Folder:    folder,
			Title:     title,
			Size:      size,
			Version:   version,
			CreatedAt: timestamppb.New(createdAt),
			UpdatedAt: timestamppb.New(updatedAt),
		})
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	var maxNotes, maxBytes int32
	err = fs.pool.QueryRow(ctx, `select maxNotes, maxBytes from tools.note_limits($1)`, req.GetUserId()).Scan(&maxNotes, &maxBytes)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &tools.ListNotesResponse{
		Notes: resNotes,
		Quota: &tools.NoteQuota{
			MaxNotes:  maxNotes,
			MaxBytes:  maxBytes,
			UsedNotes: int32(len(resNotes)),
			UsedBytes: int32(min(usedBytes, math.MaxInt32)),
		},
	}, nil
}

func (fs *folioServer) GetNote(ctx context.Context, req *tools.GetNoteRequest) (*tools.Note, error) {
	query := `
	select
		id, folder, title, size, version, createdAt, updatedAt, content,
		case when lockExpiresAt > now() then lockEditorId::text end, lockLabel, lockedAt, lockExpiresAt
	from tools.note
	where id = $1 and userId = $2
	`

	var (
		id        int32
		folder    string
		title     string
		size      int32
		version   int32
		createdAt time.Time
		updatedAt time.Time
		content   string
		editorID  *string
		label     *string
		lockedAt  *time.Time
		expiresAt *time.Time
	)

	err := fs.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId()).Scan(
		&id, &folder, &title, &size, &version, &createdAt, &updatedAt, &content,
		&editorID, &label, &lockedAt, &expiresAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, faults.ErrNoteNotFound
	}
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &tools.Note{
		Summary: &tools.NoteSummary{
			Id:        id,
			Folder:    folder,
			Title:     title,
			Size:      size,
			Version:   version,
			CreatedAt: timestamppb.New(createdAt),
			UpdatedAt: timestamppb.New(updatedAt),
		},
		Content: content,
		Lock:    lockFrom(editorID, label, lockedAt, expiresAt),
	}, nil
}

func (fs *folioServer) CreateNote(ctx context.Context, req *tools.CreateNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt from tools.create_note($1, $2, $3, $4)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetUserId(),
		req.GetFolder(),
		req.GetTitle(),
		req.GetContent(),
	))
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalCreate
	}

	switch outcode {
	case -1:
		return summary, nil
	case 0:
		return nil, faults.ErrNoteExists
	case 4:
		return nil, faults.ErrInvalidPath
	case 6:
		return nil, faults.ErrNoteLimit
	case 7:
		return nil, faults.ErrStorageLimit
	default:
		return nil, faults.ErrInternalCreate
	}
}

func (fs *folioServer) SaveNote(ctx context.Context, req *tools.SaveNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt from tools.save_note($1, $2, $3, $4, $5)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetEditorId(),
		req.GetVersion(),
		req.GetContent(),
	))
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
		return summary, nil
	case 1:
		return nil, faults.ErrNoteNotFound
	case 3:
		return nil, faults.ErrLockLost
	case 4:
		return nil, faults.ErrInvalidPath
	case 5:
		return nil, faults.ErrVersionConflict
	case 7:
		return nil, faults.ErrStorageLimit
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) RenameNote(ctx context.Context, req *tools.RenameNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt from tools.rename_note($1, $2, $3, $4, $5)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetFolder(),
		req.GetTitle(),
		req.EditorId,
	))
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
		return summary, nil
	case 0:
		return nil, faults.ErrNoteExists
	case 1:
		return nil, faults.ErrNoteNotFound
	case 3:
		return nil, faults.ErrNoteLocked
	case 4:
		return nil, faults.ErrInvalidPath
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) DeleteNote(ctx context.Context, req *tools.DeleteNoteRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.delete_note($1, $2, $3)`

	var outcode int16

	err := fs.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId(), req.EditorId).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalDelete
	}

	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "Note deleted successfully",
		}, nil
	case 1:
		return nil, faults.ErrNoteNotFound
	case 3:
		return nil, faults.ErrNoteLocked
	default:
		return nil, faults.ErrInternalDelete
	}
}
