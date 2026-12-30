package postgres

import (
	"context"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Boards struct{ *DB }

func (r Boards) List(ctx context.Context) ([]domain.Board, error) {
	rows, err := r.q(ctx).Query(ctx, `SELECT id, name, angle_min, angle_max, angle_default FROM boards ORDER BY position`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Board, error) {
		var b domain.Board
		var lo, hi, def *int
		err := row.Scan(&b.ID, &b.Name, &lo, &hi, &def)
		if err == nil && lo != nil {
			b.Angle = &domain.AngleRange{Min: *lo, Max: *hi, Default: *def}
		}
		return b, err
	})
}

type Videos struct{ *DB }

const selectVideo = `
SELECT v.id, v.submission_id, v.status, v.content_type, v.size_bytes, v.stored_bytes, v.boulder_name, v.grade,
       b.id, b.name, v.angle, s.instagram_username, s.message, s.upload_token_hash,
       v.upload_expires_at, v.duration_seconds, v.width, v.height, v.processed_at, v.files_deleted_at,
       v.caption, v.reviewed_by, v.reviewed_at, v.rejection_reason, v.rejection_note, v.last_error,
       v.ig_container_id, v.ig_container_created_at, v.ig_publish_requested_at, v.ig_media_id, v.instagram_url,
       v.created_at, v.updated_at
FROM videos v JOIN submissions s ON s.id = v.submission_id JOIN boards b ON b.id = v.board_id `

func scanVideo(row pgx.CollectableRow) (v domain.Video, err error) {
	err = row.Scan(&v.ID, &v.SubmissionID, &v.Status, &v.ContentType, &v.SizeBytes, &v.StoredBytes, &v.BoulderName, &v.Grade,
		&v.Board.ID, &v.Board.Name, &v.Angle, &v.InstagramUsername, &v.Message, &v.UploadTokenHash,
		&v.UploadExpiresAt, &v.DurationSeconds, &v.Width, &v.Height, &v.ProcessedAt, &v.FilesDeletedAt,
		&v.Caption, &v.ReviewedBy, &v.ReviewedAt, &v.RejectionReason, &v.RejectionNote, &v.LastError,
		&v.Instagram.ContainerID, &v.Instagram.ContainerCreatedAt, &v.Instagram.PublishRequestedAt, &v.Instagram.MediaID, &v.Instagram.URL,
		&v.CreatedAt, &v.UpdatedAt)
	return v, err
}

func (r Videos) CreateSubmission(ctx context.Context, s domain.Submission, videos []domain.Video) error {
	return r.WithinTx(ctx, func(ctx context.Context) error {
		_, err := r.q(ctx).Exec(ctx, `
			INSERT INTO submissions (id, instagram_username, message, upload_token_hash, consent_at, consent_ip_hash)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			s.ID, s.InstagramUsername, s.Message, s.UploadTokenHash, s.ConsentAt, s.ConsentIPHash)
		if err != nil {
			return err
		}
		for _, v := range videos {
			_, err := r.q(ctx).Exec(ctx, `
				INSERT INTO videos (id, submission_id, content_type, size_bytes, stored_bytes, boulder_name, grade, board_id, angle, upload_expires_at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				v.ID, s.ID, v.ContentType, v.SizeBytes, v.StoredBytes, v.BoulderName, v.Grade, v.Board.ID, v.Angle, v.UploadExpiresAt)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (r Videos) Get(ctx context.Context, id uuid.UUID) (domain.Video, error) {
	rows, err := r.q(ctx).Query(ctx, selectVideo+`WHERE v.id = $1`, id)
	if err != nil {
		return domain.Video{}, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, scanVideo)
	return v, notFound(err)
}

func (r Videos) List(ctx context.Context, status domain.VideoStatus, after *usecase.Cursor, limit int) ([]domain.Video, error) {
	sql, args := selectVideo+`WHERE v.status = $1`, []any{status, limit}
	if after != nil {
		sql += ` AND (v.created_at, v.id) > ($3, $4)`
		args = append(args, after.CreatedAt, after.ID)
	}
	rows, err := r.q(ctx).Query(ctx, sql+` ORDER BY v.created_at, v.id LIMIT $2`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanVideo)
}

func (r Videos) FindByShortcode(ctx context.Context, code string) (*uuid.UUID, error) {
	var id *uuid.UUID
	err := r.q(ctx).QueryRow(ctx, `SELECT (SELECT id FROM videos WHERE instagram_shortcode = $1)`, code).Scan(&id)
	return id, err
}

func (r Videos) update(ctx context.Context, id uuid.UUID, set, where string, args ...any) error {
	return r.change(ctx, "videos", id, `UPDATE videos SET updated_at = now(), `+set+` WHERE id = $1 AND `+where, args...)
}

func (r Videos) StartProcessing(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `status = 'processing'`, `status = 'pending_upload' AND upload_expires_at > now()`)
}

func (r Videos) FinishProcessing(ctx context.Context, id uuid.UUID, i usecase.MediaInfo) error {
	return r.update(ctx, id,
		`status = 'pending_review', processed_at = now(), last_error = NULL, duration_seconds = $2, width = $3, height = $4`,
		`status = 'processing'`, i.Duration.Seconds(), i.Width, i.Height)
}

func (r Videos) FailProcessing(ctx context.Context, id uuid.UUID, reason string) error {
	return r.update(ctx, id, `status = 'processing_failed', last_error = $2`, `status = 'processing'`, reason)
}

func (r Videos) RetryProcessing(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `status = 'processing'`, `status = 'processing_failed'`)
}

func (r Videos) Approve(ctx context.Context, id, moderatorID uuid.UUID, caption string) error {
	return r.update(ctx, id, `status = 'approved', caption = $3, reviewed_by = $2, reviewed_at = now()`,
		`status = 'pending_review'`, moderatorID, caption)
}

func (r Videos) Reject(ctx context.Context, id, moderatorID uuid.UUID, reason string, note *string) error {
	return r.update(ctx, id,
		`status = 'rejected', rejection_reason = $3, rejection_note = $4, reviewed_by = $2, reviewed_at = now()`,
		`status = 'pending_review'`, moderatorID, reason, note)
}

func (r Videos) StartPublishing(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `status = 'publishing'`, `status IN ('approved', 'publishing')`)
}

func (r Videos) SetContainer(ctx context.Context, id uuid.UUID, containerID string) error {
	return r.update(ctx, id, `ig_container_id = $2, ig_container_created_at = now(), ig_publish_requested_at = NULL`, `true`, containerID)
}

func (r Videos) ClearContainer(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `ig_container_id = NULL, ig_container_created_at = NULL, ig_publish_requested_at = NULL`, `true`)
}

func (r Videos) SetPublishRequested(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `ig_publish_requested_at = coalesce(ig_publish_requested_at, now())`, `true`)
}

func (r Videos) SetMediaID(ctx context.Context, id uuid.UUID, mediaID string) error {
	return r.update(ctx, id, `ig_media_id = $2`, `true`, mediaID)
}

func (r Videos) KnownMediaIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	rows, err := r.q(ctx).Query(ctx, `SELECT ig_media_id FROM videos WHERE ig_media_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	known := make(map[string]bool, len(found))
	for _, id := range found {
		known[id] = true
	}
	return known, err
}

func (r Videos) FinishPublishing(ctx context.Context, id uuid.UUID, url, shortcode string) error {
	return r.update(ctx, id, `status = 'published', instagram_url = $2, instagram_shortcode = $3, last_error = NULL`,
		`status = 'publishing'`, url, shortcode)
}

func (r Videos) FailPublishing(ctx context.Context, id uuid.UUID, reason string) error {
	return r.update(ctx, id, `status = 'publishing_failed', last_error = $2`, `status IN ('approved', 'publishing')`, reason)
}

func (r Videos) RetryPublishing(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `status = 'approved'`, `status = 'publishing_failed'`)
}

func (r Videos) Remove(ctx context.Context, id uuid.UUID) error {
	return r.update(ctx, id, `status = 'removed'`, `status = 'published'`)
}

func (r Videos) ids(ctx context.Context, sql string, args ...any) ([]uuid.UUID, error) {
	rows, err := r.q(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}

func (r Videos) ExpireUploads(ctx context.Context) ([]uuid.UUID, error) {
	return r.ids(ctx, `
		UPDATE videos SET status = 'expired', updated_at = now()
		WHERE status = 'pending_upload' AND upload_expires_at <= now() RETURNING id`)
}

func (r Videos) MarkFilesDeleted(ctx context.Context, id uuid.UUID) error {
	_, err := r.q(ctx).Exec(ctx, `UPDATE videos SET files_deleted_at = now() WHERE id = $1`, id)
	return err
}

// storageLock is an arbitrary number that identifies the lock.
const storageLock = 7_310_001

func (r Videos) LockStorage(ctx context.Context) (used int64, err error) {
	// Two statements: the sum must see what the previous holder committed.
	if _, err := r.q(ctx).Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, storageLock); err != nil {
		return 0, err
	}
	err = r.q(ctx).QueryRow(ctx, `SELECT coalesce(sum(stored_bytes), 0)::bigint FROM videos WHERE files_deleted_at IS NULL`).Scan(&used)
	return used, err
}

func (r Videos) SetStoredBytes(ctx context.Context, id uuid.UUID, n int64) error {
	_, err := r.q(ctx).Exec(ctx, `UPDATE videos SET stored_bytes = $2 WHERE id = $1`, id, n)
	return err
}

func (r Videos) ListPurgeable(ctx context.Context, t usecase.Retention) ([]uuid.UUID, error) {
	return r.ids(ctx, `
		SELECT id FROM videos WHERE files_deleted_at IS NULL AND (
			status IN ('removed', 'expired')
			OR status = 'rejected' AND updated_at < now() - $1::interval
			OR status = 'published' AND updated_at < now() - $2::interval
			OR status IN ('processing_failed', 'publishing_failed') AND updated_at < now() - $3::interval)`,
		t.RejectedFiles, t.PublishedFiles, t.FailedFiles)
}

// AnonymizeSubmissions erases who sent the videos of submissions that led to no
// publication. Submissions with a published or removed video keep their record
// of consent.
func (r Videos) AnonymizeSubmissions(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := r.q(ctx).Exec(ctx, `
		UPDATE submissions s
		SET instagram_username = 'deleted', message = NULL, consent_ip_hash = NULL, anonymized_at = now()
		WHERE anonymized_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM videos v WHERE v.submission_id = s.id AND (
				v.status NOT IN ('rejected', 'expired', 'processing_failed', 'publishing_failed')
				OR v.updated_at >= now() - $1::interval))`, olderThan)
	return tag.RowsAffected(), err
}

func (r Videos) ClaimReviewNotifications(ctx context.Context) ([]domain.Video, error) {
	ids, err := r.ids(ctx, `
		UPDATE videos SET moderators_notified_at = now()
		WHERE status = 'pending_review' AND moderators_notified_at IS NULL RETURNING id`)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	rows, err := r.q(ctx).Query(ctx, selectVideo+`WHERE v.id = ANY($1) ORDER BY v.created_at, v.id`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanVideo)
}

func (r Videos) ReleaseReviewNotifications(ctx context.Context, ids []uuid.UUID) error {
	_, err := r.q(ctx).Exec(ctx, `UPDATE videos SET moderators_notified_at = NULL WHERE id = ANY($1)`, ids)
	return err
}
