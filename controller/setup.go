package controller

import (
	"tools/controller/folio"
	"tools/controller/stencil"
	"tools/controller/userdata"
	"tools/internal/publish"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
)

func Register(server grpc.ServiceRegistrar, pool *pgxpool.Pool, pub *publish.Publisher) {
	tools.RegisterFolioServiceServer(server, folio.NewServer(pool, pub))
	tools.RegisterStencilServiceServer(server, stencil.NewServer(pool))
	tools.RegisterUserDataServiceServer(server, userdata.NewServer(pool, pub))
}
