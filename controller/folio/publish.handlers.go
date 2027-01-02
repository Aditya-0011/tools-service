package folio

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
	"tools/internal/faults"
	"tools/internal/publish"
	"uuid"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const cleanupTimeout = 10 * time.Second

func (fs *folioServer) PublishNote(ctx context.Context, req *tools.PublishNoteRequest) (*tools.PublishNoteResponse, error) {
	if !fs.pub.Enabled() {
		return nil, faults.ErrPublishDisabled
	}

	query := `select outcode, publicId::text, title, content, noteVersion, noteUpdatedAt from tools.begin_publish($1, $2, $3)`

	var (
		outcode   int16
		publicID  *string
		title     *string
		content   *string
		version   *int32
		updatedAt *time.Time
	)

	err := fs.pool.QueryRow(ctx, query, req.GetUserId(), req.GetId(), uuid.NewV4().String()).Scan(
		&outcode, &publicID, &title, &content, &version, &updatedAt,
	)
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
	case 1:
		return nil, faults.ErrNoteNotFound
	case 3:
		return nil, faults.ErrPublishEncrypted
	case 4:
		return nil, faults.ErrPublishLimit
	default:
		return nil, faults.ErrInternalUpdate
	}
	if publicID == nil || title == nil || content == nil || version == nil || updatedAt == nil {
		return nil, faults.ErrInternalUpdate
	}

	err = fs.pub.Upload(ctx, *publicID, publish.Note{Title: *title, UpdatedAt: *updatedAt, Markdown: *content})
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error uploading published note",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("publicId", *publicID),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrStorage
	}

	err = fs.pool.QueryRow(ctx, `select outcode from tools.finish_publish($1, $2, $3)`, req.GetUserId(), req.GetId(), *version).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("publicId", *publicID),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return &tools.PublishNoteResponse{
			PublicId: *publicID,
			Url:      fs.pub.URL(*publicID),
		}, nil
	case 1:
		fs.removePublished(ctx, req.GetUserId(), *publicID)
		return nil, faults.ErrNoteNotFound
	case 3:
		fs.removePublished(ctx, req.GetUserId(), *publicID)
		return nil, faults.ErrPublishEncrypted
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) UnpublishNote(ctx context.Context, req *tools.UnpublishNoteRequest) (*tools.SimpleResponse, error) {
	return fs.unpublish(ctx, req.GetUserId(), req.GetId())
}

func (fs *folioServer) AdminUnpublishNote(ctx context.Context, req *tools.AdminUnpublishRequest) (*tools.SimpleResponse, error) {
	return fs.unpublish(ctx, req.GetTargetUserId(), req.GetId())
}

func (fs *folioServer) ListPublished(ctx context.Context, req *tools.SimpleRequest) (*tools.ListPublishedResponse, error) {
	return fs.listPublished(ctx, req.GetUserId())
}

func (fs *folioServer) AdminListPublished(ctx context.Context, req *tools.TargetPublishedRequest) (*tools.ListPublishedResponse, error) {
	return fs.listPublished(ctx, req.GetTargetUserId())
}

func (fs *folioServer) AdminListAllPublished(ctx context.Context, _ *tools.SimpleRequest) (*tools.ListAllPublishedResponse, error) {
	query := `select userId, noteId, publicId::text, title, folder, publishedAt, publishedVersion, noteVersion from tools.list_all_published()`

	rows, err := fs.pool.Query(ctx, query)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	notes := make([]*tools.PublishedNoteWithOwner, 0, 64)

	for rows.Next() {
		var (
			userID           int32
			id               int32
			publicID         string
			title            string
			folder           string
			publishedAt      time.Time
			publishedVersion int32
			noteVersion      int32
		)
		if err := rows.Scan(&userID, &id, &publicID, &title, &folder, &publishedAt, &publishedVersion, &noteVersion); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		notes = append(notes, &tools.PublishedNoteWithOwner{
			UserId:      userID,
			Id:          id,
			PublicId:    publicID,
			Url:         fs.pub.URL(publicID),
			Title:       title,
			Folder:      folder,
			PublishedAt: timestamppb.New(publishedAt),
			Outdated:    noteVersion > publishedVersion,
		})
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &tools.ListAllPublishedResponse{
		PublishingEnabled: fs.pub.Enabled(),
		Notes:             notes,
	}, nil
}

func (fs *folioServer) unpublish(ctx context.Context, userID, noteID int32) (*tools.SimpleResponse, error) {
	if !fs.pub.Enabled() {
		return nil, faults.ErrPublishDisabled
	}

	query := `select publicId::text from tools.published_note where noteId = $1 and userId = $2 and publishedAt is not null`

	var publicID string

	err := fs.pool.QueryRow(ctx, query, noteID, userID).Scan(&publicID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, faults.ErrNotPublished
	}
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(noteID)),
			slog.Int("userId", int(userID)),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	if err := fs.pub.Remove(ctx, publicID); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error deleting published note",
			slog.Int("noteId", int(noteID)),
			slog.Int("userId", int(userID)),
			slog.String("publicId", publicID),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrStorage
	}

	var outcode int16

	err = fs.pool.QueryRow(ctx, `select outcode from tools.unpublish_note($1, $2)`, userID, noteID).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("noteId", int(noteID)),
			slog.Int("userId", int(userID)),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "Note unpublished successfully",
		}, nil
	case 1:
		return nil, faults.ErrNotPublished
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) listPublished(ctx context.Context, userID int32) (*tools.ListPublishedResponse, error) {
	query := `select noteId, publicId::text, title, folder, publishedAt, publishedVersion, noteVersion from tools.list_published($1)`

	rows, err := fs.pool.Query(ctx, query, userID)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(userID)),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	notes := make([]*tools.PublishedNote, 0, 16)

	for rows.Next() {
		var (
			id               int32
			publicID         string
			title            string
			folder           string
			publishedAt      time.Time
			publishedVersion int32
			noteVersion      int32
		)
		if err := rows.Scan(&id, &publicID, &title, &folder, &publishedAt, &publishedVersion, &noteVersion); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(userID)),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		notes = append(notes, &tools.PublishedNote{
			Id:          id,
			PublicId:    publicID,
			Url:         fs.pub.URL(publicID),
			Title:       title,
			Folder:      folder,
			PublishedAt: timestamppb.New(publishedAt),
			Outdated:    noteVersion > publishedVersion,
		})
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("userId", int(userID)),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &tools.ListPublishedResponse{
		PublishingEnabled: fs.pub.Enabled(),
		Notes:             notes,
	}, nil
}

func (fs *folioServer) fillPublished(ctx context.Context, summary *tools.NoteSummary) {
	if summary == nil {
		return
	}
	query := `select publicId::text from tools.published_note where noteId = $1 and publishedAt is not null`

	var publicID string

	err := fs.pool.QueryRow(ctx, query, summary.GetId()).Scan(&publicID)
	if errors.Is(err, pgx.ErrNoRows) {
		return
	}
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelWarn, "error reading publish state",
			slog.Int("noteId", int(summary.GetId())),
			slog.String("error", err.Error()),
		)
		return
	}
	summary.PublicId = publicID
	summary.Published = true
}

func (fs *folioServer) removePublished(ctx context.Context, userID int32, publicIDs ...string) {
	if len(publicIDs) == 0 {
		return
	}
	if !fs.pub.Enabled() {
		slog.LogAttrs(ctx, slog.LevelError, "published notes left in storage: publishing isn't configured",
			slog.Int("userId", int(userID)),
			slog.String("publicIds", strings.Join(publicIDs, ",")),
		)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if err := fs.pub.Remove(ctx, publicIDs...); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "published notes left in storage",
			slog.Int("userId", int(userID)),
			slog.String("publicIds", strings.Join(publicIDs, ",")),
			slog.String("error", err.Error()),
		)
	}
}
