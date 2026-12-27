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

// Publishing posts approved videos to Instagram. Progress is saved after each
// step, and Instagram's own container status decides what to do next, so a
// retry never posts a second time.
type Publishing struct {
	Videos    VideoRepository
	Storage   Storage
	Instagram Instagram
	URLTTL    time.Duration // validity of the link Instagram downloads from
}

const (
	quotaWait         = 30 * time.Minute
	containerPoll     = 30 * time.Second
	containerMaxWait  = 30 * time.Minute
	publishClockSkew  = 5 * time.Minute
	errLostPublishing = "Instagram published the video but its post could not be identified; it was not posted again"
)

// ErrInstagramQuota is returned by the gateway when Instagram refuses a post
// because of the daily limit.
var ErrInstagramQuota = errors.New("instagram publishing limit reached")

func (p *Publishing) Run(ctx context.Context, job domain.Job) error {
	err := p.run(ctx, job.VideoID)
	if errors.Is(err, ErrInstagramQuota) {
		return &domain.SnoozeError{For: quotaWait, Reason: "Instagram's daily limit is reached"}
	}
	return err
}

func (p *Publishing) run(ctx context.Context, id uuid.UUID) error {
	v, err := p.Videos.Get(ctx, id)
	if err != nil {
		return err
	}
	if v.Status != domain.StatusApproved && v.Status != domain.StatusPublishing {
		return nil // an earlier attempt finished it
	}
	if v.Instagram.MediaID != nil {
		return p.finish(ctx, v, *v.Instagram.MediaID)
	}
	if v.Instagram.ContainerID == nil {
		return p.createContainer(ctx, v)
	}

	container := *v.Instagram.ContainerID
	status, detail, err := p.Instagram.ContainerStatus(ctx, container)
	if err != nil {
		return err
	}
	switch status {
	case ContainerFinished:
		return p.publish(ctx, v, container)

	case ContainerPublished:
		// The answer to an earlier publish call was lost.
		mediaID, err := p.findPublished(ctx, v)
		if err != nil {
			return err
		}
		return p.saveAndFinish(ctx, v, mediaID)

	case ContainerInProgress:
		if v.Instagram.PublishRequestedAt != nil {
			// Never drop this container: it may still be published.
			return errors.New("Instagram is still publishing the video")
		}
		if t := v.Instagram.ContainerCreatedAt; t != nil && time.Since(*t) > containerMaxWait {
			if err := p.Videos.ClearContainer(ctx, v.ID); err != nil {
				return err
			}
			return errors.New("Instagram took too long to prepare the video")
		}
		return &domain.SnoozeError{For: containerPoll, Reason: "Instagram is preparing the video"}

	case ContainerError, ContainerExpired:
		// Neither was published, so a new container is safe.
		if err := p.Videos.ClearContainer(ctx, v.ID); err != nil {
			return err
		}
		return fmt.Errorf("Instagram could not use the video (%s): %s", status, detail)
	}
	return fmt.Errorf("unknown Instagram container status %q", status)
}

func (p *Publishing) createContainer(ctx context.Context, v domain.Video) error {
	used, total, err := p.Instagram.Quota(ctx)
	if err != nil {
		return err
	}
	if used >= total {
		return ErrInstagramQuota // the video stays "approved" while it waits
	}
	url, err := p.Storage.PresignGet(ctx, v.ProcessedKey(), p.URLTTL)
	if err != nil {
		return err
	}
	if err := p.Videos.StartPublishing(ctx, v.ID); err != nil {
		return err
	}
	caption := ""
	if v.Caption != nil {
		caption = *v.Caption
	}
	container, err := p.Instagram.CreateContainer(ctx, url, caption)
	if err != nil {
		return err
	}
	if err := p.Videos.SetContainer(ctx, v.ID, container); err != nil {
		return err
	}
	return &domain.SnoozeError{For: containerPoll, Reason: "Instagram is preparing the video"}
}

func (p *Publishing) publish(ctx context.Context, v domain.Video, container string) error {
	// Saved before the call, in case its answer never arrives.
	if err := p.Videos.SetPublishRequested(ctx, v.ID); err != nil {
		return err
	}
	mediaID, err := p.Instagram.Publish(ctx, container)
	if err != nil {
		return err
	}
	return p.saveAndFinish(ctx, v, mediaID)
}

// findPublished looks for the post among the latest ones: same caption, posted
// after the publish call, and not the post of another video.
func (p *Publishing) findPublished(ctx context.Context, v domain.Video) (string, error) {
	recent, err := p.Instagram.RecentMedia(ctx)
	if err != nil {
		return "", err
	}
	ids := make([]string, len(recent))
	for i, m := range recent {
		ids[i] = m.ID
	}
	known, err := p.Videos.KnownMediaIDs(ctx, ids)
	if err != nil {
		return "", err
	}
	caption := ""
	if v.Caption != nil {
		caption = strings.TrimSpace(*v.Caption)
	}
	var matches []string
	for _, m := range recent {
		if known[m.ID] || strings.TrimSpace(m.Caption) != caption {
			continue
		}
		if t := v.Instagram.PublishRequestedAt; t != nil && m.PublishedAt.Before(t.Add(-publishClockSkew)) {
			continue
		}
		matches = append(matches, m.ID)
	}
	if len(matches) != 1 {
		return "", errors.New(errLostPublishing)
	}
	return matches[0], nil
}

func (p *Publishing) saveAndFinish(ctx context.Context, v domain.Video, mediaID string) error {
	if err := p.Videos.SetMediaID(ctx, v.ID, mediaID); err != nil {
		return err
	}
	return p.finish(ctx, v, mediaID)
}

func (p *Publishing) finish(ctx context.Context, v domain.Video, mediaID string) error {
	m, err := p.Instagram.Media(ctx, mediaID)
	if err != nil {
		return err
	}
	code := m.Shortcode
	if code == "" {
		code, _ = domain.InstagramShortcode(m.URL)
	}
	if code == "" || m.URL == "" {
		return errors.New("Instagram did not return the post's link")
	}
	if v.Status == domain.StatusApproved { // retried after publishing_failed
		if err := p.Videos.StartPublishing(ctx, v.ID); err != nil {
			return err
		}
	}
	return p.Videos.FinishPublishing(ctx, v.ID, m.URL, code)
}

func (p *Publishing) GiveUp(ctx context.Context, id uuid.UUID, reason string) error {
	return p.Videos.FailPublishing(ctx, id, reason)
}
