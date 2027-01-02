package stencil

import (
	"context"
	"log/slog"
	"time"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func (ss *stencilServer) ListPatterns(ctx context.Context, req *tools.SimpleRequest) (*tools.ListPatternsResponse, error) {
	query := `select id, title, pattern, delimiter, hasHeader, trim, updatedAt from tools.pattern where userId = $1 order by lower(title), id`

	rows, err := ss.pool.Query(ctx, query, req.GetUserId())
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	resPatterns := make([]*tools.Pattern, 0, 32)

	for rows.Next() {
		var (
			id        int32
			title     string
			pattern   string
			delimiter string
			hasHeader bool
			trim      bool
			updatedAt time.Time
		)
		if err := rows.Scan(&id, &title, &pattern, &delimiter, &hasHeader, &trim, &updatedAt); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(req.GetUserId())),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		resPatterns = append(resPatterns, &tools.Pattern{
			Id:        id,
			Title:     title,
			Pattern:   pattern,
			Delimiter: delimiter,
			HasHeader: hasHeader,
			Trim:      trim,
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

	return &tools.ListPatternsResponse{
		Patterns: resPatterns,
	}, nil
}

func (ss *stencilServer) SavePattern(ctx context.Context, req *tools.SavePatternRequest) (*tools.Pattern, error) {
	query := `select outcode, patternId, patternTitle, patternText, patternDelimiter, patternHasHeader, patternTrim, patternUpdatedAt from tools.save_pattern($1, $2, $3, $4, $5, $6, $7)`

	outcode, pattern, err := scanPattern(ss.pool.QueryRow(ctx, query,
		req.GetId(),
		req.GetUserId(),
		req.GetTitle(),
		req.GetPattern(),
		req.GetDelimiter(),
		req.GetHasHeader(),
		req.GetTrim(),
	))
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("patternId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		if req.GetId() == 0 {
			return nil, faults.ErrInternalCreate
		}
		return nil, faults.ErrInternalUpdate
	}

	return pattern, saveError(outcode, req.GetId() == 0)
}

func (ss *stencilServer) DeletePattern(ctx context.Context, req *tools.DeleteRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.delete_pattern($1, $2)`

	var outcode int16

	err := ss.pool.QueryRow(ctx, query, req.GetId(), req.GetUserId()).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("patternId", int(req.GetId())),
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalDelete
	}

	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "Pattern deleted successfully",
		}, nil
	case 1:
		return nil, faults.ErrPatternNotFound
	default:
		return nil, faults.ErrInternalDelete
	}
}

func saveError(outcode int16, create bool) error {
	switch outcode {
	case -1:
		return nil
	case 0:
		return faults.ErrPatternExists
	case 1:
		return faults.ErrPatternNotFound
	case 4:
		return faults.ErrInvalidPattern
	case 6:
		return faults.ErrPatternLimit
	}
	if create {
		return faults.ErrInternalCreate
	}
	return faults.ErrInternalUpdate
}
