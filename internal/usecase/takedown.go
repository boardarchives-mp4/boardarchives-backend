package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

type Takedowns struct {
	Tx        Transactor
	Takedowns TakedownRepository
	Videos    VideoRepository
	Jobs      JobQueue
	Captcha   Captcha
	Guard     Guard
}

type NewTakedown struct {
	InstagramURL, Reason, Details, ContactEmail, TurnstileToken, IP string
}

func (t *Takedowns) Create(ctx context.Context, in NewTakedown) error {
	in.InstagramURL = strings.TrimSpace(in.InstagramURL)
	in.ContactEmail = strings.TrimSpace(in.ContactEmail)
	e := &domain.ValidationError{}
	if utf8.RuneCountInString(in.InstagramURL) > domain.MaxTakedownURLLength || !domain.IsInstagramURL(in.InstagramURL) {
		e.Add("instagram_url", "must be a link to an Instagram post")
	}
	if !domain.ValidTakedownReason(in.Reason) {
		e.Add("reason", "is not a known reason")
	}
	if utf8.RuneCountInString(in.Details) > domain.MaxTakedownDetailsLength {
		e.Add("details", fmt.Sprintf("must be at most %d characters", domain.MaxTakedownDetailsLength))
	}
	if in.ContactEmail != "" && !validEmail(in.ContactEmail) {
		e.Add("contact_email", "must be an email address")
	}
	checkCaptchaToken(e, in.TurnstileToken)
	if err := e.OrNil(); err != nil {
		return err
	}
	if err := t.Guard.hit(ctx, "takedown", ipBucket(in.IP), LimitTakedownsPerIP); err != nil {
		return err
	}
	if err := t.Captcha.Verify(ctx, in.TurnstileToken, in.IP); err != nil {
		return err
	}

	req := domain.Takedown{
		ID:           newID(),
		InstagramURL: in.InstagramURL,
		Reason:       in.Reason,
		Details:      optional(in.Details),
		ContactEmail: optional(in.ContactEmail),
	}
	if code, ok := domain.InstagramShortcode(in.InstagramURL); ok {
		req.Shortcode = &code
	}
	var err error
	if req.VideoID, err = t.match(ctx, req); err != nil {
		return err
	}
	return t.Takedowns.Create(ctx, req)
}

func (t *Takedowns) match(ctx context.Context, req domain.Takedown) (*uuid.UUID, error) {
	if req.VideoID != nil || req.Shortcode == nil {
		return req.VideoID, nil
	}
	return t.Videos.FindByShortcode(ctx, *req.Shortcode)
}

func (t *Takedowns) List(ctx context.Context, status domain.TakedownStatus, after *Cursor, limit int) ([]domain.Takedown, *Cursor, error) {
	items, err := t.Takedowns.List(ctx, status, after, limit+1)
	if err != nil {
		return nil, nil, err
	}
	items, next := page(items, limit, func(r domain.Takedown) Cursor { return Cursor{r.CreatedAt, r.ID} })
	return items, next, nil
}

func (t *Takedowns) Resolve(ctx context.Context, id, moderatorID uuid.UUID, decision, note string) (out domain.Takedown, err error) {
	status := domain.TakedownStatus(decision)
	e := &domain.ValidationError{}
	if status != domain.TakedownRemoved && status != domain.TakedownDeclined {
		e.Add("decision", "must be removed or declined")
	}
	if utf8.RuneCountInString(note) > domain.MaxTakedownNoteLength {
		e.Add("note", fmt.Sprintf("must be at most %d characters", domain.MaxTakedownNoteLength))
	}
	if err := e.OrNil(); err != nil {
		return out, err
	}
	err = t.Tx.WithinTx(ctx, func(ctx context.Context) error {
		req, err := t.Takedowns.Get(ctx, id)
		if err != nil {
			return err
		}
		// The video may have been published after the request came in.
		videoID, err := t.match(ctx, req)
		if err != nil {
			return err
		}
		if err := t.Takedowns.Resolve(ctx, id, moderatorID, status, videoID, optional(note)); err != nil {
			return err
		}
		if status == domain.TakedownRemoved && videoID != nil {
			// ErrInvalidState: already removed by another request.
			if err := t.Videos.Remove(ctx, *videoID); err != nil && !errors.Is(err, domain.ErrInvalidState) {
				return err
			}
			post, err := t.Videos.ListPost(ctx, *videoID)
			if err != nil {
				return err
			}
			for _, v := range post {
				if err := t.Jobs.Enqueue(ctx, domain.JobDeleteFiles, v.ID); err != nil {
					return err
				}
			}
		}
		out, err = t.Takedowns.Get(ctx, id)
		return err
	})
	return out, err
}
