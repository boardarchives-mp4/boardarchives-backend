package usecase

import (
	"context"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

type Moderation struct {
	Tx         Transactor
	Videos     VideoRepository
	Jobs       JobQueue
	Storage    Storage
	PreviewTTL time.Duration
}

// Page trims a list fetched with limit+1 items and tells where the next starts.
func page[T any](items []T, limit int, pos func(T) Cursor) ([]T, *Cursor) {
	if len(items) <= limit {
		return items, nil
	}
	items = items[:limit]
	c := pos(items[limit-1])
	return items, &c
}

func (m *Moderation) List(ctx context.Context, status domain.VideoStatus, after *Cursor, limit int) ([]domain.Video, *Cursor, error) {
	items, err := m.Videos.List(ctx, status, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	items, next := page(items, limit, func(v domain.Video) Cursor { return Cursor{v.CreatedAt, v.ID} })
	return items, next, nil
}

// Get returns a video and a signed URL of its preview, or "" if it has none.
func (m *Moderation) Get(ctx context.Context, id uuid.UUID) (domain.Video, string, error) {
	v, err := m.Videos.Get(ctx, id)
	if err != nil || !v.HasPreview() {
		return v, "", err
	}
	url, err := m.Storage.PresignGet(ctx, v.PreviewKey(), m.PreviewTTL)
	return v, url, err
}

var (
	hashtagPattern = regexp.MustCompile(`#[\p{L}\p{N}_]`)
	mentionPattern = regexp.MustCompile(`@[A-Za-z0-9._]`)
)

func (m *Moderation) Approve(ctx context.Context, id, moderatorID uuid.UUID, caption *string) (domain.Video, error) {
	e := &domain.ValidationError{}
	switch {
	case caption == nil:
		e.Add("caption", "is required, but can be empty")
	case utf8.RuneCountInString(*caption) > domain.MaxCaptionLength:
		e.Add("caption", fmt.Sprintf("must be at most %d characters", domain.MaxCaptionLength))
	case len(hashtagPattern.FindAllString(*caption, -1)) > domain.MaxCaptionHashtags:
		e.Add("caption", fmt.Sprintf("must have at most %d hashtags", domain.MaxCaptionHashtags))
	case len(mentionPattern.FindAllString(*caption, -1)) > domain.MaxCaptionMentions:
		e.Add("caption", fmt.Sprintf("must have at most %d mentions", domain.MaxCaptionMentions))
	}
	if err := e.OrNil(); err != nil {
		return domain.Video{}, err
	}
	return m.change(ctx, id, func(ctx context.Context) error {
		if err := m.Videos.Approve(ctx, id, moderatorID, *caption); err != nil {
			return err
		}
		return m.Jobs.Enqueue(ctx, domain.JobPublish, id)
	})
}

// Reject declines a video and queues the deletion of its files.
func (m *Moderation) Reject(ctx context.Context, id, moderatorID uuid.UUID, reason, note string) (domain.Video, error) {
	e := &domain.ValidationError{}
	if !domain.ValidRejectionReason(reason) {
		e.Add("reason", "is not a known reason")
	}
	if utf8.RuneCountInString(note) > domain.MaxRejectionNoteLength {
		e.Add("note", fmt.Sprintf("must be at most %d characters", domain.MaxRejectionNoteLength))
	}
	if err := e.OrNil(); err != nil {
		return domain.Video{}, err
	}
	return m.change(ctx, id, func(ctx context.Context) error {
		if err := m.Videos.Reject(ctx, id, moderatorID, reason, optional(note)); err != nil {
			return err
		}
		return m.Jobs.Enqueue(ctx, domain.JobDeleteFiles, id)
	})
}

// Retry queues the failed step again.
func (m *Moderation) Retry(ctx context.Context, id uuid.UUID) (domain.Video, error) {
	return m.change(ctx, id, func(ctx context.Context) error {
		v, err := m.Videos.Get(ctx, id)
		if err != nil {
			return err
		}
		step, kind := m.Videos.RetryProcessing, domain.JobProcess
		switch v.Status {
		case domain.StatusProcessingFailed:
		case domain.StatusPublishingFailed:
			step, kind = m.Videos.RetryPublishing, domain.JobPublish
		default:
			return domain.ErrInvalidState
		}
		if v.FilesDeletedAt != nil {
			return domain.ErrFilesDeleted
		}
		if err := step(ctx, id); err != nil {
			return err
		}
		return m.Jobs.Enqueue(ctx, kind, id)
	})
}

func (m *Moderation) change(ctx context.Context, id uuid.UUID, fn func(context.Context) error) (v domain.Video, err error) {
	err = m.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := fn(ctx); err != nil {
			return err
		}
		v, err = m.Videos.Get(ctx, id)
		return err
	})
	return v, err
}
