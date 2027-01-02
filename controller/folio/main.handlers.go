package folio

import (
	"time"
	"tools/internal/publish"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type folioServer struct {
	tools.UnimplementedFolioServiceServer
	pool *pgxpool.Pool
	pub  *publish.Publisher
}

func NewServer(pool *pgxpool.Pool, pub *publish.Publisher) tools.FolioServiceServer {
	return &folioServer{pool: pool, pub: pub}
}

func scanSummary(row pgx.Row) (int16, *tools.NoteSummary, error) {
	var (
		outcode   int16
		id        *int32
		folder    *string
		title     *string
		size      *int32
		version   *int32
		createdAt *time.Time
		updatedAt *time.Time
		encrypted *bool
	)
	if err := row.Scan(&outcode, &id, &folder, &title, &size, &version, &createdAt, &updatedAt, &encrypted); err != nil {
		return 0, nil, err
	}
	if outcode != -1 || id == nil {
		return outcode, nil, nil
	}
	return outcode, &tools.NoteSummary{
		Id:        *id,
		Folder:    *folder,
		Title:     *title,
		Size:      *size,
		Version:   *version,
		CreatedAt: timestamppb.New(*createdAt),
		UpdatedAt: timestamppb.New(*updatedAt),
		Encrypted: encrypted != nil && *encrypted,
	}, nil
}

func lockFrom(editorID, label *string, lockedAt, expiresAt *time.Time) *tools.NoteLock {
	if editorID == nil || expiresAt == nil {
		return nil
	}
	lock := &tools.NoteLock{
		EditorId:  *editorID,
		ExpiresAt: timestamppb.New(*expiresAt),
	}
	if label != nil {
		lock.EditorLabel = *label
	}
	if lockedAt != nil {
		lock.LockedAt = timestamppb.New(*lockedAt)
	}
	return lock
}
