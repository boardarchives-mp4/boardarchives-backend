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
	Songs      SongCatalog // nil when not available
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
	if err != nil {
		return v, "", err
	}
	url, err := m.preview(ctx, v)
	return v, url, err
}

func (m *Moderation) preview(ctx context.Context, v domain.Video) (string, error) {
	if !v.HasPreview() {
		return "", nil
	}
	return m.Storage.PresignGet(ctx, v.PreviewKey(), m.PreviewTTL)
}

type ReviewedVideo struct {
	domain.Video
	PreviewURL string // "" if it has none
}

// GetSubmission returns the videos of a submission in order.
func (m *Moderation) GetSubmission(ctx context.Context, id uuid.UUID) ([]ReviewedVideo, error) {
	videos, err := m.Videos.ListSubmission(ctx, id)
	if err != nil {
		return nil, err
	}
	if len(videos) == 0 {
		return nil, domain.ErrNotFound
	}
	out := make([]ReviewedVideo, len(videos))
	for i, v := range videos {
		url, err := m.preview(ctx, v)
		if err != nil {
			return nil, err
		}
		out[i] = ReviewedVideo{v, url}
	}
	return out, nil
}

var (
	hashtagPattern = regexp.MustCompile(`#[\p{L}\p{N}_]`)
	mentionPattern = regexp.MustCompile(`@[A-Za-z0-9._]`)
)

type Approval struct {
	// VideoIDs must be all the videos awaiting review, so that none is posted
	// unseen and none is left behind.
	VideoIDs []uuid.UUID
	Caption  *string
	// KeepSong keeps the uploader's song. Otherwise SongID replaces it, "" for none.
	KeepSong bool
	SongID   string
}

// Approve makes one post of the videos of a submission that await review: a
// Reel if there is one, a carousel if there are several.
func (m *Moderation) Approve(ctx context.Context, submissionID, moderatorID uuid.UUID, in Approval) ([]ReviewedVideo, error) {
	e := &domain.ValidationError{}
	switch caption := in.Caption; {
	case caption == nil:
		e.Add("caption", "is required, but can be empty")
	case utf8.RuneCountInString(*caption) > domain.MaxCaptionLength:
		e.Add("caption", fmt.Sprintf("must be at most %d characters", domain.MaxCaptionLength))
	case len(hashtagPattern.FindAllString(*caption, -1)) > domain.MaxCaptionHashtags:
		e.Add("caption", fmt.Sprintf("must have at most %d hashtags", domain.MaxCaptionHashtags))
	case len(mentionPattern.FindAllString(*caption, -1)) > domain.MaxCaptionMentions:
		e.Add("caption", fmt.Sprintf("must have at most %d mentions", domain.MaxCaptionMentions))
	}
	chosen := make(map[uuid.UUID]bool, len(in.VideoIDs))
	for _, id := range in.VideoIDs {
		chosen[id] = true
	}
	if len(chosen) == 0 {
		e.Add("video_ids", "must contain at least one video")
	}
	songID := optional(in.SongID)
	if songID != nil && len(chosen) > 1 {
		e.Add("song_id", "is only possible with a single video")
	}
	if err := e.OrNil(); err != nil {
		return nil, err
	}

	// Outside the transaction, which should not wait for Instagram.
	if in.KeepSong && len(chosen) == 1 {
		videos, err := m.Videos.ListSubmission(ctx, submissionID)
		if err != nil {
			return nil, err
		}
		for _, v := range videos {
			if chosen[v.ID] && v.Status == domain.StatusPendingReview && v.Song != nil {
				songID = &v.Song.ID
			}
		}
	}
	var song *domain.Song
	if songID != nil {
		var err error
		if song, err = findSong(ctx, m.Songs, *songID); err != nil {
			return nil, err
		}
	}

	err := m.Tx.WithinTx(ctx, func(ctx context.Context) error {
		videos, err := m.Videos.LockSubmission(ctx, submissionID)
		if err != nil {
			return err
		}
		if len(videos) == 0 {
			return domain.ErrNotFound
		}
		var ids []uuid.UUID
		notReady := false
		for _, v := range videos {
			switch v.Status {
			case domain.StatusPendingUpload, domain.StatusProcessing:
				notReady = true
			case domain.StatusPendingReview:
				if !chosen[v.ID] {
					return domain.ErrInvalidState
				}
				ids = append(ids, v.ID)
			}
		}
		if len(ids) != len(chosen) {
			return domain.ErrInvalidState
		}
		if notReady {
			return domain.ErrSubmissionNotReady
		}
		if err := m.Videos.Approve(ctx, ids, moderatorID, *in.Caption, song); err != nil {
			return err
		}
		return m.Jobs.Enqueue(ctx, domain.JobPublish, ids[0])
	})
	if err != nil {
		return nil, err
	}
	return m.GetSubmission(ctx, submissionID)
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

// Retry queues the failed step again. A failed publication is retried for the
// whole post.
func (m *Moderation) Retry(ctx context.Context, id uuid.UUID) (domain.Video, error) {
	return m.change(ctx, id, func(ctx context.Context) error {
		v, err := m.Videos.Get(ctx, id)
		if err != nil {
			return err
		}
		step, kind, target := m.Videos.RetryProcessing, domain.JobProcess, id
		switch v.Status {
		case domain.StatusProcessingFailed:
		case domain.StatusPublishingFailed:
			step, kind, target = m.Videos.RetryPublishing, domain.JobPublish, *v.PostID
		default:
			return domain.ErrInvalidState
		}
		if v.FilesDeletedAt != nil {
			return domain.ErrFilesDeleted
		}
		if err := step(ctx, target); err != nil {
			return err
		}
		return m.Jobs.Enqueue(ctx, kind, target)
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
