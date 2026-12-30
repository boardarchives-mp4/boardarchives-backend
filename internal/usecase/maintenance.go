package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

// Retention is how long things are kept after the last change of status.
type Retention struct {
	PublishedFiles time.Duration
	FailedFiles    time.Duration
	UploaderData   time.Duration // of submissions that led to no publication
	TakedownData   time.Duration // contact email and details, once resolved
}

// Maintenance groups the recurring tasks.
type Maintenance struct {
	Tx         Transactor
	Videos     VideoRepository
	Takedowns  TakedownRepository
	Moderators ModeratorRepository
	Sessions   SessionRepository
	Jobs       JobQueue
	Limiter    RateLimiter
	Storage    Storage
	Mailer     Mailer
	Instagram  Instagram                // nil when not configured
	Tokens     InstagramTokenRepository // nil when not configured
	Retention  Retention
	SiteURL    string
}

const (
	tokenRefreshBefore = 20 * 24 * time.Hour
	finishedJobsKept   = 30 * 24 * time.Hour
)

// ExpireUploads expires uploads past their deadline and deletes their files.
func (m *Maintenance) ExpireUploads(ctx context.Context) error {
	return m.Tx.WithinTx(ctx, func(ctx context.Context) error {
		ids, err := m.Videos.ExpireUploads(ctx)
		if err != nil {
			return err
		}
		return m.enqueueDeletion(ctx, ids)
	})
}

// Purge applies the retention rules. It also catches videos whose file
// deletion failed earlier.
func (m *Maintenance) Purge(ctx context.Context) error {
	ids, err := m.Videos.ListPurgeable(ctx, m.Retention)
	if err != nil {
		return err
	}
	if err := m.enqueueDeletion(ctx, ids); err != nil {
		return err
	}
	_, err1 := m.Videos.AnonymizeSubmissions(ctx, m.Retention.UploaderData)
	_, err2 := m.Takedowns.Anonymize(ctx, m.Retention.TakedownData)
	return errors.Join(err1, err2,
		m.Sessions.DeleteExpired(ctx),
		m.Limiter.DeleteExpired(ctx),
		m.Jobs.DeleteFinished(ctx, finishedJobsKept))
}

func (m *Maintenance) enqueueDeletion(ctx context.Context, ids []uuid.UUID) error {
	for _, id := range ids {
		if err := m.Jobs.Enqueue(ctx, domain.JobDeleteFiles, id); err != nil {
			return err
		}
	}
	return nil
}

// DeleteFiles is the delete_files job.
func (m *Maintenance) DeleteFiles(ctx context.Context, job domain.Job) error {
	v, err := m.Videos.Get(ctx, job.VideoID)
	if err != nil {
		return err
	}
	switch v.Status {
	case domain.StatusRemoved, domain.StatusExpired, domain.StatusRejected, domain.StatusPublished,
		domain.StatusProcessingFailed, domain.StatusPublishingFailed:
	default:
		return nil // a moderator retried it in the meantime
	}
	if err := m.Storage.Delete(ctx, v.OriginalKey(), v.ProcessedKey(), v.PreviewKey()); err != nil {
		return err
	}
	return m.Videos.MarkFilesDeleted(ctx, v.ID)
}

// RefreshToken renews the Instagram token well before it expires.
func (m *Maintenance) RefreshToken(ctx context.Context) error {
	if m.Instagram == nil {
		return nil
	}
	t, err := m.Tokens.Get(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil || t.ExpiresAt == nil || time.Until(*t.ExpiresAt) > tokenRefreshBefore {
		return err
	}
	fresh, err := m.Instagram.RefreshToken(ctx, t.Value)
	if err != nil {
		return fmt.Errorf("refresh Instagram token expiring on %s: %w", t.ExpiresAt.Format(time.DateOnly), err)
	}
	return m.Tokens.Save(ctx, fresh)
}

// Notify emails the moderators about what is new. One email covers everything
// since the previous run, so a submission of 20 videos does not send 20.
func (m *Maintenance) Notify(ctx context.Context) error {
	mods, err := m.Moderators.List(ctx)
	if err != nil {
		return err
	}
	var to []string
	for _, mod := range mods {
		if mod.DisabledAt == nil {
			to = append(to, mod.Email)
		}
	}
	if len(to) == 0 {
		return nil
	}
	return errors.Join(m.notifyVideos(ctx, to), m.notifyTakedowns(ctx, to))
}

func (m *Maintenance) notifyVideos(ctx context.Context, to []string) error {
	videos, err := m.Videos.ClaimReviewNotifications(ctx)
	if err != nil || len(videos) == 0 {
		return err
	}
	var b strings.Builder
	ids := make([]uuid.UUID, len(videos))
	for i, v := range videos {
		ids[i] = v.ID
		details := v.Board.Name
		if v.Grade != nil {
			details = *v.Grade + ", " + details
		}
		fmt.Fprintf(&b, "- %s (%s)", v.BoulderName, details)
		if v.InstagramUsername != nil {
			fmt.Fprintf(&b, " from @%s", *v.InstagramUsername)
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\nReview: %s/moderation\n", m.SiteURL)
	err = m.Mailer.Send(ctx, Email{to, fmt.Sprintf("%d video(s) to review", len(videos)), b.String()})
	if err != nil {
		return errors.Join(err, m.Videos.ReleaseReviewNotifications(context.WithoutCancel(ctx), ids))
	}
	return nil
}

func (m *Maintenance) notifyTakedowns(ctx context.Context, to []string) error {
	reqs, err := m.Takedowns.ClaimNotifications(ctx)
	if err != nil || len(reqs) == 0 {
		return err
	}
	var b strings.Builder
	ids := make([]uuid.UUID, len(reqs))
	for i, r := range reqs {
		ids[i] = r.ID
		fmt.Fprintf(&b, "- %s: %s\n", r.Reason, r.InstagramURL)
	}
	fmt.Fprintf(&b, "\nHandle: %s/moderation\n", m.SiteURL)
	err = m.Mailer.Send(ctx, Email{to, fmt.Sprintf("%d removal request(s)", len(reqs)), b.String()})
	if err != nil {
		return errors.Join(err, m.Takedowns.ReleaseNotifications(context.WithoutCancel(ctx), ids))
	}
	return nil
}
