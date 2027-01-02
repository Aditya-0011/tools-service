package folio

import (
	"context"
	"log/slog"

	"tools/internal/faults"

	"github.com/Aditya-0011/infra-common/contracts/go/tools"
)

func (fs *folioServer) GetNoteVault(ctx context.Context, req *tools.SimpleRequest) (*tools.GetNoteVaultResponse, error) {
	query := `select kdfSalt, kdfIterations, wrappedKey, recoverySalt, recoveryIterations, recoveryWrappedKey, version from tools.get_note_vault($1)`
	rows, err := fs.pool.Query(ctx, query, req.GetUserId())
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	defer rows.Close()

	res := &tools.GetNoteVaultResponse{}
	if rows.Next() {
		var vault tools.NoteVault
		if err := rows.Scan(
			&vault.KdfSalt, &vault.KdfIterations, &vault.WrappedKey,
			&vault.RecoverySalt, &vault.RecoveryIterations, &vault.RecoveryWrappedKey,
			&vault.Version,
		); err != nil {
			slog.LogAttrs(ctx, slog.LevelError, "error scanning rows",
				slog.Int("userId", int(req.GetUserId())),
				slog.String("error", err.Error()),
			)
			return nil, faults.ErrInternal
		}
		res.Vault = &vault
	}
	if err := rows.Err(); err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error iterating rows",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternal
	}
	return res, nil
}

func (fs *folioServer) SetupNoteVault(ctx context.Context, req *tools.SetupNoteVaultRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.setup_note_vault($1, $2, $3, $4, $5, $6, $7)`
	var outcode int16
	err := fs.pool.QueryRow(ctx, query,
		req.GetUserId(),
		req.GetKdfSalt(),
		req.GetKdfIterations(),
		req.GetWrappedKey(),
		req.GetRecoverySalt(),
		req.GetRecoveryIterations(),
		req.GetRecoveryWrappedKey(),
	).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalCreate
	}
	return setupVaultResult(outcode)
}

func (fs *folioServer) UpdateNoteVault(ctx context.Context, req *tools.UpdateNoteVaultRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.update_note_vault($1, $2, $3, $4, $5, $6, $7, $8)`
	var outcode int16
	err := fs.pool.QueryRow(ctx, query,
		req.GetUserId(),
		req.GetVersion(),
		req.GetKdfSalt(),
		req.GetKdfIterations(),
		req.GetWrappedKey(),
		req.RecoverySalt,
		req.RecoveryIterations,
		req.RecoveryWrappedKey,
	).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalUpdate
	}
	return updateVaultResult(outcode)
}

func (fs *folioServer) ResetNoteVault(ctx context.Context, req *tools.SimpleRequest) (*tools.SimpleResponse, error) {
	query := `select outcode from tools.reset_note_vault($1)`
	var outcode int16
	err := fs.pool.QueryRow(ctx, query, req.GetUserId()).Scan(&outcode)
	if err != nil {
		slog.LogAttrs(ctx, slog.LevelError, "error querying database",
			slog.Int("userId", int(req.GetUserId())),
			slog.String("error", err.Error()),
		)
		return nil, faults.ErrInternalDelete
	}
	return resetVaultResult(outcode)
}

func setupVaultResult(outcode int16) (*tools.SimpleResponse, error) {
	switch outcode {
	case -1:
		return &tools.SimpleResponse{Message: "Encryption set up successfully"}, nil
	case 0:
		return nil, faults.ErrVaultExists
	case 4:
		return nil, faults.ErrInvalidVault
	default:
		return nil, faults.ErrInternalCreate
	}
}

func updateVaultResult(outcode int16) (*tools.SimpleResponse, error) {
	switch outcode {
	case -1:
		return &tools.SimpleResponse{Message: "Encryption updated successfully"}, nil
	case 0:
		return nil, faults.ErrVaultConflict
	case 1:
		return nil, faults.ErrVaultNotFound
	case 4:
		return nil, faults.ErrInvalidVault
	default:
		return nil, faults.ErrInternalUpdate
	}
}

func resetVaultResult(outcode int16) (*tools.SimpleResponse, error) {
	switch outcode {
	case -1:
		return &tools.SimpleResponse{Message: "Encryption reset successfully"}, nil
	case 1:
		return nil, faults.ErrVaultNotFound
	case 3:
		return nil, faults.ErrVaultLocked
	default:
		return nil, faults.ErrInternalDelete
	}
}
