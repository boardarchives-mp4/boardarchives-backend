package postgres

import (
	"context"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Takedowns struct{ *DB }

const takedownColumns = `id, status, video_id, instagram_url, instagram_shortcode, reason, details, contact_email, created_at, resolved_at`

func scanTakedown(row pgx.CollectableRow) (t domain.Takedown, err error) {
	err = row.Scan(&t.ID, &t.Status, &t.VideoID, &t.InstagramURL, &t.Shortcode, &t.Reason, &t.Details, &t.ContactEmail, &t.CreatedAt, &t.ResolvedAt)
	return t, err
}

func (r Takedowns) Create(ctx context.Context, t domain.Takedown) error {
	_, err := r.q(ctx).Exec(ctx, `
		INSERT INTO takedown_requests (id, video_id, instagram_url, instagram_shortcode, reason, details, contact_email)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		t.ID, t.VideoID, t.InstagramURL, t.Shortcode, t.Reason, t.Details, t.ContactEmail)
	return err
}

func (r Takedowns) Get(ctx context.Context, id uuid.UUID) (domain.Takedown, error) {
	rows, err := r.q(ctx).Query(ctx, `SELECT `+takedownColumns+` FROM takedown_requests WHERE id = $1`, id)
	if err != nil {
		return domain.Takedown{}, err
	}
	t, err := pgx.CollectExactlyOneRow(rows, scanTakedown)
	return t, notFound(err)
}

func (r Takedowns) List(ctx context.Context, status domain.TakedownStatus, after *usecase.Cursor, limit int) ([]domain.Takedown, error) {
	sql, args := `SELECT `+takedownColumns+` FROM takedown_requests WHERE status = $1`, []any{status, limit}
	if after != nil {
		sql += ` AND (created_at, id) > ($3, $4)`
		args = append(args, after.CreatedAt, after.ID)
	}
	rows, err := r.q(ctx).Query(ctx, sql+` ORDER BY created_at, id LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTakedown)
}

func (r Takedowns) Resolve(ctx context.Context, id, moderatorID uuid.UUID, status domain.TakedownStatus, videoID *uuid.UUID, note *string) error {
	return r.change(ctx, "takedown_requests", id, `
		UPDATE takedown_requests SET status = $3, video_id = $4, note = $5, resolved_by = $2, resolved_at = now()
		WHERE id = $1 AND status = 'open'`, moderatorID, status, videoID, note)
}

func (r Takedowns) Anonymize(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := r.q(ctx).Exec(ctx, `
		UPDATE takedown_requests SET contact_email = NULL, details = NULL, note = NULL, anonymized_at = now()
		WHERE anonymized_at IS NULL AND resolved_at < now() - $1::interval`, olderThan)
	return tag.RowsAffected(), err
}

func (r Takedowns) ClaimNotifications(ctx context.Context) ([]domain.Takedown, error) {
	rows, err := r.q(ctx).Query(ctx, `
		UPDATE takedown_requests SET moderators_notified_at = now()
		WHERE status = 'open' AND moderators_notified_at IS NULL RETURNING `+takedownColumns)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanTakedown)
}

func (r Takedowns) ReleaseNotifications(ctx context.Context, ids []uuid.UUID) error {
	_, err := r.q(ctx).Exec(ctx, `UPDATE takedown_requests SET moderators_notified_at = NULL WHERE id = ANY($1)`, ids)
	return err
}
