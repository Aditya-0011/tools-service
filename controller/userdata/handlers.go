package userdata

import (
	"context"
	"log/slog"
	"tools/internal/faults"

	"github.com/Aditya-0011/common/contracts/go/tools"
	"github.com/jackc/pgx/v5/pgxpool"
)

type userDataServer struct {
	tools.UnimplementedUserDataServiceServer
	pool *pgxpool.Pool
}

func NewServer(pool *pgxpool.Pool) tools.UserDataServiceServer {
	return &userDataServer{pool: pool}
}

func (us *userDataServer) PurgeUser(ctx context.Context, req *tools.PurgeUserRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.delete_user_data($1)`

	var outcode int16

	err := us.pool.QueryRow(ctx, query, req.GetTargetUserId()).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.Int("targetUserId", int(req.GetTargetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalDelete
	}

	return purgeResult(outcode)
}

func (us *userDataServer) ListUserIds(ctx context.Context, req *tools.ListUserIdsRequest) (*tools.UserIdsResponse, error) {
	query := `select userId from tools.list_user_ids()`

	rows, err := us.pool.Query(ctx, query)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	userIDs := make([]int32, 0, 16)

	for rows.Next() {
		var userID int32
		if err := rows.Scan(&userID); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(req.GetUserId())),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		userIDs = append(userIDs, userID)
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}

	return &tools.UserIdsResponse{
		UserIds: userIDs,
	}, nil
}

func purgeResult(outcode int16) (*tools.SimpleResponse, error) {
	switch outcode {
	case -1:
		return &tools.SimpleResponse{
			Message: "User data deleted successfully",
		}, nil
	default:
		return nil, faults.ErrInternalDelete
	}
}
