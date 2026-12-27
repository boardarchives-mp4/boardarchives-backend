package postgres

import (
	"context"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Moderators struct{ *DB }

const moderatorColumns = `m.id, m.email, m.display_name, m.password_hash, m.disabled_at`

func scanModerator(row pgx.CollectableRow) (m domain.Moderator, err error) {
	err = row.Scan(&m.ID, &m.Email, &m.DisplayName, &m.PasswordHash, &m.DisabledAt)
	return m, err
}

func (r Moderators) Create(ctx context.Context, m domain.Moderator) error {
	_, err := r.q(ctx).Exec(ctx, `INSERT INTO moderators (id, email, display_name, password_hash) VALUES ($1, $2, $3, $4)`,
		m.ID, m.Email, m.DisplayName, m.PasswordHash)
	if isUniqueViolation(err) {
		return domain.ErrAlreadyExists
	}
	return err
}

func (r Moderators) GetByEmail(ctx context.Context, email string) (domain.Moderator, error) {
	return r.one(ctx, `SELECT `+moderatorColumns+` FROM moderators m WHERE email = $1`, email)
}

func (db *DB) one(ctx context.Context, sql string, args ...any) (domain.Moderator, error) {
	rows, err := db.q(ctx).Query(ctx, sql, args...)
	if err != nil {
		return domain.Moderator{}, err
	}
	m, err := pgx.CollectExactlyOneRow(rows, scanModerator)
	return m, notFound(err)
}

func (r Moderators) List(ctx context.Context) ([]domain.Moderator, error) {
	rows, err := r.q(ctx).Query(ctx, `SELECT `+moderatorColumns+` FROM moderators m ORDER BY email`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanModerator)
}

func (r Moderators) SetPassword(ctx context.Context, email, hash string) error {
	return r.updateAndLogOut(ctx, `UPDATE moderators SET password_hash = $2 WHERE email = $1 RETURNING id`, true, email, hash)
}

func (r Moderators) SetDisabled(ctx context.Context, email string, disabled bool) error {
	return r.updateAndLogOut(ctx, `
		UPDATE moderators SET disabled_at = CASE WHEN $2 THEN coalesce(disabled_at, now()) END
		WHERE email = $1 RETURNING id`, disabled, email, disabled)
}

func (r Moderators) updateAndLogOut(ctx context.Context, sql string, logOut bool, args ...any) error {
	return r.WithinTx(ctx, func(ctx context.Context) error {
		var id uuid.UUID
		if err := r.q(ctx).QueryRow(ctx, sql, args...).Scan(&id); err != nil || !logOut {
			return notFound(err)
		}
		_, err := r.q(ctx).Exec(ctx, `DELETE FROM sessions WHERE moderator_id = $1`, id)
		return err
	})
}

type Sessions struct{ *DB }

func (r Sessions) Create(ctx context.Context, tokenHash []byte, moderatorID uuid.UUID, ttl time.Duration) error {
	_, err := r.q(ctx).Exec(ctx, `INSERT INTO sessions (token_hash, moderator_id, expires_at) VALUES ($1, $2, now() + $3::interval)`,
		tokenHash, moderatorID, ttl)
	return err
}

func (r Sessions) GetModerator(ctx context.Context, tokenHash []byte) (domain.Moderator, error) {
	return r.one(ctx, `SELECT `+moderatorColumns+` FROM sessions s JOIN moderators m ON m.id = s.moderator_id
		WHERE s.token_hash = $1 AND s.expires_at > now() AND m.disabled_at IS NULL`, tokenHash)
}

func (r Sessions) Delete(ctx context.Context, tokenHash []byte) error {
	_, err := r.q(ctx).Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (r Sessions) DeleteExpired(ctx context.Context) error {
	_, err := r.q(ctx).Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return err
}

// RateLimiter counts events in fixed windows. Being in the database, the
// limits hold across restarts and several API instances.
type RateLimiter struct{ *DB }

func (r RateLimiter) Hit(ctx context.Context, key string, l usecase.Limit) error {
	var count int
	var left time.Duration
	err := r.q(ctx).QueryRow(ctx, `
		INSERT INTO rate_limits AS r (key, count, resets_at) VALUES ($1, 1, now() + $2::interval)
		ON CONFLICT (key) DO UPDATE SET
			count = CASE WHEN r.resets_at <= now() THEN 1 ELSE r.count + 1 END,
			resets_at = CASE WHEN r.resets_at <= now() THEN excluded.resets_at ELSE r.resets_at END
		RETURNING count, resets_at - now()`, key, l.Window).Scan(&count, &left)
	if err != nil {
		return err
	}
	if count > l.Max {
		return &domain.RateLimitError{RetryAfter: left}
	}
	return nil
}

func (r RateLimiter) Reset(ctx context.Context, key string) error {
	_, err := r.q(ctx).Exec(ctx, `DELETE FROM rate_limits WHERE key = $1`, key)
	return err
}

func (r RateLimiter) DeleteExpired(ctx context.Context) error {
	_, err := r.q(ctx).Exec(ctx, `DELETE FROM rate_limits WHERE resets_at <= now()`)
	return err
}

// Cipher encrypts secrets kept in the database.
type Cipher interface {
	Encrypt(plain string) ([]byte, error)
	Decrypt(sealed []byte) (string, error)
}

type InstagramTokens struct {
	*DB
	Cipher Cipher
}

func (r InstagramTokens) Get(ctx context.Context) (t usecase.InstagramToken, err error) {
	var sealed []byte
	err = r.q(ctx).QueryRow(ctx, `SELECT ciphertext, expires_at FROM instagram_token`).Scan(&sealed, &t.ExpiresAt)
	if err != nil {
		return t, notFound(err)
	}
	t.Value, err = r.Cipher.Decrypt(sealed)
	return t, err
}

func (r InstagramTokens) Save(ctx context.Context, t usecase.InstagramToken) error {
	sealed, err := r.Cipher.Encrypt(t.Value)
	if err != nil {
		return err
	}
	_, err = r.q(ctx).Exec(ctx, `
		INSERT INTO instagram_token (ciphertext, expires_at) VALUES ($1, $2)
		ON CONFLICT (singleton) DO UPDATE SET ciphertext = excluded.ciphertext, expires_at = excluded.expires_at, refreshed_at = now()`,
		sealed, t.ExpiresAt)
	return err
}
