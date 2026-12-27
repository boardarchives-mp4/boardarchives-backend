package postgres

import (
	"context"
	"errors"
	"time"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Jobs is a queue in the database, so a job is created in the same transaction
// as the change of status that calls for it.
type Jobs struct{ *DB }

var maxAttempts = map[domain.JobKind]int{
	domain.JobProcess:     3,
	domain.JobPublish:     5,
	domain.JobDeleteFiles: 5,
}

func (r Jobs) Enqueue(ctx context.Context, kind domain.JobKind, videoID uuid.UUID) error {
	_, err := r.q(ctx).Exec(ctx, `
		INSERT INTO jobs (kind, video_id, max_attempts) VALUES ($1, $2, $3)
		ON CONFLICT (kind, video_id) WHERE status IN ('queued', 'running') DO NOTHING`, kind, videoID, maxAttempts[kind])
	return err
}

// Claim takes the next due job. A running job whose lease ran out belongs to a
// worker that died, and is taken over first.
func (r Jobs) Claim(ctx context.Context, kind domain.JobKind, lease time.Duration) (*domain.Job, error) {
	var j domain.Job
	err := r.q(ctx).QueryRow(ctx, `
		UPDATE jobs SET status = 'running', attempts = attempts + 1, locked_until = now() + $2::interval
		WHERE id = (
			SELECT id FROM jobs
			WHERE kind = $1 AND (status = 'queued' AND run_at <= now() OR status = 'running' AND locked_until <= now())
			ORDER BY status = 'running' DESC, run_at, id
			FOR UPDATE SKIP LOCKED LIMIT 1)
		RETURNING id, kind, video_id, attempts, max_attempts`, kind, lease).
		Scan(&j.ID, &j.Kind, &j.VideoID, &j.Attempts, &j.MaxAttempts)
	if errors.Is(err, pgx.ErrNoRows) || isUniqueViolation(err) {
		// Unique violation: another worker is publishing (jobs_one_publishing).
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

// update only touches the job if this worker still holds it: a takeover
// changes the number of attempts.
func (r Jobs) update(ctx context.Context, j domain.Job, set string, args ...any) error {
	tag, err := r.q(ctx).Exec(ctx, `UPDATE jobs SET `+set+` WHERE id = $1 AND attempts = $2 AND status = 'running'`,
		append([]any{j.ID, j.Attempts}, args...)...)
	if err == nil && tag.RowsAffected() == 0 {
		err = domain.ErrInvalidState
	}
	return err
}

func (r Jobs) Extend(ctx context.Context, j domain.Job, lease time.Duration) error {
	return r.update(ctx, j, `locked_until = now() + $3::interval`, lease)
}

func (r Jobs) Done(ctx context.Context, j domain.Job) error {
	return r.update(ctx, j, `status = 'done', finished_at = now(), last_error = NULL`)
}

func (r Jobs) Retry(ctx context.Context, j domain.Job, after time.Duration, reason string) error {
	return r.update(ctx, j, `status = 'queued', run_at = now() + $3::interval, last_error = $4`, after, reason)
}

func (r Jobs) Snooze(ctx context.Context, j domain.Job, after time.Duration, reason string) error {
	return r.update(ctx, j, `status = 'queued', attempts = attempts - 1, run_at = now() + $3::interval, last_error = $4`, after, reason)
}

func (r Jobs) Fail(ctx context.Context, j domain.Job, reason string) error {
	return r.update(ctx, j, `status = 'failed', finished_at = now(), last_error = $3`, reason)
}

func (r Jobs) DeleteFinished(ctx context.Context, olderThan time.Duration) error {
	_, err := r.q(ctx).Exec(ctx, `DELETE FROM jobs WHERE status IN ('done', 'failed') AND finished_at < now() - $1::interval`, olderThan)
	return err
}
