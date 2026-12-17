package accounts

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/go-sql-driver/mysql"
)

type MySQL struct{ pool *sql.DB }

func NewMySQL(pool *sql.DB) *MySQL { return &MySQL{pool: pool} }

func (m *MySQL) CheckSchema(ctx context.Context) error {
	rows, err := m.pool.QueryContext(ctx, `SELECT a.id, a.username, a.role, a.store_name, a.password_hash, s.token_hash, s.expires_at
		FROM accounts a JOIN account_sessions s ON s.account_id = a.id WHERE 1 = 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func (m *MySQL) Create(ctx context.Context, a Account, hash []byte) error {
	_, err := m.pool.ExecContext(ctx, `INSERT INTO accounts (username, role, store_name, password_hash) VALUES (?, ?, ?, ?)`,
		a.Username, a.Role, a.StoreName, hash)
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1062 {
		return ErrTaken
	}
	return err
}

func (m *MySQL) ByName(ctx context.Context, name string) (Account, []byte, error) {
	var a Account
	var hash []byte
	err := m.pool.QueryRowContext(ctx, `SELECT id, username, role, store_name, password_hash FROM accounts WHERE username = ?`, name).
		Scan(&a.ID, &a.Username, &a.Role, &a.StoreName, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrLogin
	}
	return a, hash, err
}

func (m *MySQL) SaveSession(ctx context.Context, id uint64, token [32]byte, old *[32]byte) error {
	tx, err := m.pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if old != nil {
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_sessions WHERE token_hash = ?`, old[:]); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_sessions (token_hash, account_id, expires_at)
		VALUES (?, ?, TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6)))`, token[:], id, int64(Lifetime.Seconds())); err != nil {
		return err
	}
	return tx.Commit()
}

func (m *MySQL) BySession(ctx context.Context, token [32]byte) (Account, error) {
	var a Account
	err := m.pool.QueryRowContext(ctx, `SELECT a.id, a.username, a.role, a.store_name FROM account_sessions s JOIN accounts a
		ON a.id = s.account_id WHERE s.token_hash = ? AND s.expires_at > UTC_TIMESTAMP(6)`, token[:]).
		Scan(&a.ID, &a.Username, &a.Role, &a.StoreName)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrSession
	}
	return a, err
}

func (m *MySQL) DeleteSession(ctx context.Context, token [32]byte) error {
	_, err := m.pool.ExecContext(ctx, `DELETE FROM account_sessions WHERE token_hash = ?`, token[:])
	return err
}

func (m *MySQL) Prune(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := m.pool.ExecContext(attempt, `DELETE FROM account_sessions WHERE expires_at <= UTC_TIMESTAMP(6) ORDER BY expires_at LIMIT 1000`)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("prune expired account sessions", "error", err)
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}
