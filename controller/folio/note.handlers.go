package folio

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (fs *folioServer) ListNotes(ctx context.Context, req *tools.SimpleRequest) (*tools.ListNotesResponse, error) {
	query := `
	select n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted, coalesce(pn.publicId::text, '')
	from tools.note n
	left join tools.published_note pn on pn.noteId = n.id and pn.publishedAt is not null
	where n.userId = $1
	order by lower(n.folder), lower(n.title), n.id
	`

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
	var usedPublished int32

	for rows.Next() {
		var (
			id        int32
			folder    string
			title     string
			size      int32
			version   int32
			createdAt time.Time
			updatedAt time.Time
			encrypted bool
			publicID  string
		)
		if err := rows.Scan(&id, &folder, &title, &size, &version, &createdAt, &updatedAt, &encrypted, &publicID); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(req.GetUserId())),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		usedBytes += int64(size)
		if publicID != "" {
			usedPublished++
		}
		resNotes = append(resNotes, &tools.NoteSummary{
			Id:        id,
			Folder:    folder,
			Title:     title,
			Size:      size,
			Version:   version,
			CreatedAt: timestamppb.New(createdAt),
			UpdatedAt: timestamppb.New(updatedAt),
			Encrypted: encrypted,
			PublicId:  publicID,
			Published: publicID != "",
		})
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	var maxNotes, maxBytes, maxPublished int32
	err = fs.pool.QueryRow(ctx, `select maxNotes, maxBytes, maxPublished from tools.note_limits($1)`, req.GetUserId()).Scan(&maxNotes, &maxBytes, &maxPublished)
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
			MaxNotes:      maxNotes,
			MaxBytes:      maxBytes,
			UsedNotes:     int32(len(resNotes)),
			UsedBytes:     int32(min(usedBytes, math.MaxInt32)),
			MaxPublished:  maxPublished,
			UsedPublished: usedPublished,
		},
	}, nil
}

func (fs *folioServer) GetNote(ctx context.Context, req *tools.GetNoteRequest) (*tools.Note, error) {
	query := `
	select
		n.id, n.folder, n.title, n.size, n.version, n.createdAt, n.updatedAt, n.encrypted, n.content,
		case when n.lockExpiresAt > now() then n.lockEditorId::text end, n.lockLabel, n.lockedAt, n.lockExpiresAt,
		coalesce(pn.publicId::text, '')
	from tools.note n
	left join tools.published_note pn on pn.noteId = n.id and pn.publishedAt is not null
	where n.id = $1 and n.userId = $2
	`

	var (
		id        int32
		folder    string
		title     string
		size      int32
		version   int32
		createdAt time.Time
		updatedAt time.Time
		encrypted bool
		content   string
		editorID  *string
		label     *string
		lockedAt  *time.Time
		expiresAt *time.Time
		publicID  string
	)

	err := fs.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId()).Scan(
		&id, &folder, &title, &size, &version, &createdAt, &updatedAt, &encrypted, &content,
		&editorID, &label, &lockedAt, &expiresAt, &publicID,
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
			Encrypted: encrypted,
			PublicId:  publicID,
			Published: publicID != "",
		},
		Content:   content,
		Lock:      lockFrom(editorID, label, lockedAt, expiresAt),
		Encrypted: encrypted,
	}, nil
}

func (fs *folioServer) CreateNote(ctx context.Context, req *tools.CreateNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted from tools.create_note($1, $2, $3, $4, $5)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetUserId(),
		req.GetFolder(),
		req.GetTitle(),
		req.GetContent(),
		req.GetEncrypted(),
	))
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalCreate
	}

	return createResult(outcode, summary)
}

func createResult(outcode int16, summary *tools.NoteSummary) (*tools.NoteSummary, error) {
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
	case 10:
		return nil, faults.ErrNoVault
	case 11:
		return nil, faults.ErrInvalidEncrypted
	default:
		return nil, faults.ErrInternalCreate
	}
}

func (fs *folioServer) SaveNote(ctx context.Context, req *tools.SaveNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted from tools.save_note($1, $2, $3, $4, $5, $6, $7, $8)`

	outcode, summary, err := scanSummary(fs.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetEditorId(),
		req.GetVersion(),
		req.GetContent(),
		req.GetEncrypted(),
		req.GetHistory(),
		req.GetSource(),
	))
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	res, err := saveResult(outcode, summary)
	if err != nil {
		return nil, err
	}
	fs.fillPublished(ctx, res)
	return res, nil
}

func saveResult(outcode int16, summary *tools.NoteSummary) (*tools.NoteSummary, error) {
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
	case 10:
		return nil, faults.ErrNoVault
	case 11:
		return nil, faults.ErrInvalidEncrypted
	case 12:
		return nil, faults.ErrUnpublishFirst
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) RenameNote(ctx context.Context, req *tools.RenameNoteRequest) (*tools.NoteSummary, error) {
	query := `select outcode, noteId, noteFolder, noteTitle, noteSize, noteVersion, noteCreatedAt, noteUpdatedAt, noteEncrypted from tools.rename_note($1, $2, $3, $4, $5)`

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
		fs.fillPublished(ctx, summary)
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
	query := `select outcode, publicId::text from tools.delete_note($1, $2, $3)`

	var (
		outcode  int16
		publicID *string
	)

	err := fs.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId(), req.EditorId).Scan(&outcode, &publicID)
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
		if publicID != nil {
			fs.removePublished(ctx, req.GetUserId(), *publicID)
		}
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
