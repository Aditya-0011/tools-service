package folio

import (
	"context"
	"log/slog"
	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (fs *folioServer) MoveFolder(ctx context.Context, req *tools.MoveFolderRequest) (*tools.SimpleResponse, error) {
	query := `select outcode, clashFolder, clashTitle from tools.move_folder($1, $2, $3)`

	var (
		outcode     int16
		clashFolder *string
		clashTitle  *string
	)

	err := fs.pool.QueryRow(ctx, query, req.GetUserId(), req.GetFromFolder(), req.GetToFolder()).Scan(&outcode, &clashFolder, &clashTitle)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}

	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "Folder moved successfully",
		}, nil
	case 0:
		return nil, clashError(clashFolder, clashTitle)
	case 1:
		return nil, faults.ErrFolderNotFound
	case 4:
		return nil, faults.ErrInvalidPath
	case 8:
		return nil, faults.ErrFolderIntoItself
	case 9:
		return nil, faults.ErrFolderLimits
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func (fs *folioServer) DeleteFolder(ctx context.Context, req *tools.DeleteFolderRequest) (*tools.SimpleResponse, error) {
	query := `select outcode, publicIds::text[] from tools.delete_folder($1, $2)`

	var (
		outcode   int16
		publicIDs []string
	)

	err := fs.pool.QueryRow(ctx, query, req.GetUserId(), req.GetFolder()).Scan(&outcode, &publicIDs)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalDelete
	}

	switch outcode {
	case -1:
		fs.removePublished(ctx, req.GetUserId(), publicIDs...)
		return &tools.SimpleResponse{
			Message: "Folder deleted successfully",
		}, nil
	case 1:
		return nil, faults.ErrFolderNotFound
	case 3:
		return nil, faults.ErrFolderLocked
	case 4:
		return nil, faults.ErrInvalidPath
	default:
		return nil, faults.ErrInternalDelete
	}
}

func clashError(folder, title *string) error {
	if folder == nil || title == nil {
		return faults.ErrFolderClash
	}
	path := *title
	if *folder != "" {
		path = *folder + "/" + *title
	}
	return status.Errorf(codes.AlreadyExists, "%q already exists in the destination folder", path)
}
