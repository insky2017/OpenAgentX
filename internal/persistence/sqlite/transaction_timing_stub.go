//go:build !cgo

package sqlite

import (
	"context"
	"database/sql"
)

func beginMeasured(ctx context.Context, db *sql.DB, readOnly bool) (*sql.Tx, error) {
	return db.BeginTx(ctx, &sql.TxOptions{ReadOnly: readOnly})
}
