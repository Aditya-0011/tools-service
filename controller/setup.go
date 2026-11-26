package controller

import (
	"tools/controller/folio"
	"tools/controller/stencil"
	"tools/controller/userdata"

	"github.com/Aditya-0011/common/contracts/go/tools"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
)

func Register(server grpc.ServiceRegistrar, pool *pgxpool.Pool) {
	tools.RegisterFolioServiceServer(server, folio.NewServer(pool))
	tools.RegisterStencilServiceServer(server, stencil.NewServer(pool))
	tools.RegisterUserDataServiceServer(server, userdata.NewServer(pool))
}
