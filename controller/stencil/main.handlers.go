package stencil

import (
	"time"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type stencilServer struct {
	tools.UnimplementedStencilServiceServer
	pool *pgxpool.Pool
}

func NewServer(pool *pgxpool.Pool) tools.StencilServiceServer {
	return &stencilServer{pool: pool}
}

func scanPattern(row pgx.Row) (int16, *tools.Pattern, error) {
	var (
		outcode   int16
		id        *int32
		title     *string
		pattern   *string
		delimiter *string
		hasHeader *bool
		trim      *bool
		updatedAt *time.Time
	)
	if err := row.Scan(&outcode, &id, &title, &pattern, &delimiter, &hasHeader, &trim, &updatedAt); err != nil {
		return 0, nil, err
	}
	if outcode != -1 || id == nil {
		return outcode, nil, nil
	}
	return outcode, &tools.Pattern{
		Id:        *id,
		Title:     *title,
		Pattern:   *pattern,
		Delimiter: *delimiter,
		HasHeader: *hasHeader,
		Trim:      *trim,
		UpdatedAt: timestamppb.New(*updatedAt),
	}, nil
}
