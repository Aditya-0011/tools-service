package userdata

import (
	"context"
	"log/slog"
	"tools/internal/faults"
	"tools/internal/publish"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5/pgxpool"
)

type userDataServer struct {
	tools.UnimplementedUserDataServiceServer
	pool *pgxpool.Pool
	pub  *publish.Publisher
}

func NewServer(pool *pgxpool.Pool, pub *publish.Publisher) tools.UserDataServiceServer {
	return &userDataServer{pool: pool, pub: pub}
}

func (us *userDataServer) PurgeUser(ctx context.Context, req *tools.PurgeUserRequest) (*tools.SimpleResponse, error) {
	if err := us.removePublished(ctx, req); err != nil {
		return nil, err
	}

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

func (us *userDataServer) removePublished(ctx context.Context, req *tools.PurgeUserRequest) error {
	query := `select publicId::text, publishedAt is not null from tools.published_note where userId = $1 order by noteId`

	rows, err := us.pool.Query(ctx, query, req.GetTargetUserId())
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.Int("targetUserId", int(req.GetTargetUserId())),
			slog.String("error", err.Error()),
		)
		return faults.ErrInternalDelete
	}

	defer rows.Close()

	var (
		publicIDs []string
		published bool
	)

	for rows.Next() {
		var (
			publicID string
			live     bool
		)
		if err := rows.Scan(&publicID, &live); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("targetUserId", int(req.GetTargetUserId())),
				slog.String("error", err.Error()),
			)
			return faults.ErrInternalDelete
		}
		publicIDs = append(publicIDs, publicID)
		published = published || live
	}

	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("targetUserId", int(req.GetTargetUserId())),
			slog.String("error", err.Error()),
		)
		return faults.ErrInternalDelete
	}

	if len(publicIDs) == 0 {
		return nil
	}
	if !us.pub.Enabled() {
		if published {
			return faults.ErrPublishDisabled
		}
		return nil
	}
	if err := us.pub.Remove(ctx, publicIDs...); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error deleting published notes",
			slog.Int("targetUserId", int(req.GetTargetUserId())),
			slog.String("error", err.Error()),
		)
		return faults.ErrStorage
	}
	return nil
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
