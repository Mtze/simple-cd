package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type Session struct {
	IDHash    string    `db:"id_hash"`
	Subject   string    `db:"subject"`
	Username  string    `db:"username"`
	Name      string    `db:"name"`
	Email     string    `db:"email"`
	Roles     []string  `db:"roles"`
	IDToken   string    `db:"id_token"`
	ExpiresAt time.Time `db:"expires_at"`
	CreatedAt time.Time `db:"created_at"`
	// RolesCheckedAt is when the roles last came from Keycloak.
	RolesCheckedAt time.Time `db:"roles_checked_at"`
}

func (s *Store) CreateSession(ctx context.Context, x Session) error {
	if x.Roles == nil {
		x.Roles = []string{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO sessions (id_hash, subject, username, name, email, roles, id_token, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`, x.IDHash, x.Subject, x.Username, x.Name, x.Email, x.Roles, x.IDToken, x.ExpiresAt)
	return err
}

// Session returns a session that has not expired.
func (s *Store) Session(ctx context.Context, idHash string) (*Session, error) {
	rows, err := s.db.Query(ctx, `SELECT id_hash, subject, username, name, email, roles, id_token, expires_at, created_at, roles_checked_at
		FROM sessions WHERE id_hash = $1 AND expires_at > now()`, idHash)
	if err != nil {
		return nil, err
	}
	x, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[Session])
	return x, notFound(err)
}

// ClaimRoleRefresh marks the roles of a session as checked now, but only if
// they were last checked at seen. Of several requests that find the same
// session due, exactly one wins and calls Keycloak.
func (s *Store) ClaimRoleRefresh(ctx context.Context, idHash string, seen time.Time) (bool, error) {
	tag, err := s.db.Exec(ctx, `UPDATE sessions SET roles_checked_at = now() WHERE id_hash = $1 AND roles_checked_at = $2`, idHash, seen)
	return tag.RowsAffected() == 1, err
}

// UpdateSessionUser stores the user data of a refreshed ID token.
func (s *Store) UpdateSessionUser(ctx context.Context, idHash, name, email string, roles []string) error {
	_, err := s.db.Exec(ctx, `UPDATE sessions SET name = $2, email = $3, roles = $4 WHERE id_hash = $1`, idHash, name, email, roles)
	return err
}

func (s *Store) DeleteSession(ctx context.Context, idHash string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, idHash)
	return err
}

// DeleteExpiredAuth removes expired sessions.
func (s *Store) DeleteExpiredAuth(ctx context.Context) error {
	_, err := s.db.Exec(ctx, `DELETE FROM sessions WHERE expires_at < now()`)
	return err
}
