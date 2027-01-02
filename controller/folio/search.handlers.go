package folio

import (
	"context"
	"log/slog"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (fs *folioServer) SearchNotes(ctx context.Context, req *tools.SearchNotesRequest) (*tools.SearchNotesResponse, error) {
	query := `
	select noteId, folder, title, size, version, createdAt, updatedAt, coalesce(publicId::text, ''), snippet
	from tools.search_notes($1, $2, $3, $4)
	`

	folders := req.GetFolders()
	if folders == nil {
		folders = []string{}
	}

	rows, err := fs.pool.Query(ctx, query, req.GetUserId(), req.GetQuery(), req.GetTyping(), folders)
	if err != nil {
		return nil, searchFailed(ctx, req, err)
	}
	defer rows.Close()

	matches := make([]*tools.NoteMatch, 0, 10)
	for rows.Next() {
		var (
			note      tools.NoteSummary
			createdAt time.Time
			updatedAt time.Time
			snippet   string
		)
		if err := rows.Scan(&note.Id, &note.Folder, &note.Title, &note.Size, &note.Version, &createdAt, &updatedAt, &note.PublicId, &snippet); err != nil {
			return nil, searchFailed(ctx, req, err)
		}
		note.CreatedAt = timestamppb.New(createdAt)
		note.UpdatedAt = timestamppb.New(updatedAt)
		note.Published = note.PublicId != ""
		matches = append(matches, &tools.NoteMatch{Note: &note, Snippet: snippet})
	}
	if err := rows.Err(); err != nil {
		return nil, searchFailed(ctx, req, err)
	}

	return &tools.SearchNotesResponse{Matches: matches}, nil
}

func searchFailed(ctx context.Context, req *tools.SearchNotesRequest, err error) error {
	slog.LogAttrs(ctx, slog.LevelError, "error searching notes",
		slog.Int("userId", int(req.GetUserId())),
		slog.String("error", err.Error()),
	)
	return faults.ErrInternal
}
