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

// Publishing posts approved videos to Instagram: a Reel for a video approved
// alone, a carousel for several approved together. Progress is saved after each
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

// run takes the ID of a post, which is that of its first video.
func (p *Publishing) run(ctx context.Context, id uuid.UUID) error {
	post, err := p.Videos.ListPost(ctx, id)
	if err != nil {
		return err
	}
	if len(post) == 0 {
		return domain.ErrNotFound
	}
	v := post[0]
	if v.Status != domain.StatusApproved && v.Status != domain.StatusPublishing {
		return nil // an earlier attempt finished it
	}
	if v.Instagram.MediaID != nil {
		return p.finish(ctx, v, *v.Instagram.MediaID)
	}
	if v.Instagram.ContainerID == nil {
		return p.createContainer(ctx, post)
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

// createContainer prepares a Reel for a single video, and a carousel for several.
func (p *Publishing) createContainer(ctx context.Context, post []domain.Video) error {
	v := post[0]
	used, total, err := p.Instagram.Quota(ctx)
	if err != nil {
		return err
	}
	if used >= total {
		return ErrInstagramQuota // the post stays "approved" while it waits
	}
	if err := p.Videos.StartPublishing(ctx, v.ID); err != nil {
		return err
	}
	caption := ""
	if v.Caption != nil {
		caption = *v.Caption
	}
	var container string
	if len(post) == 1 {
		url, err := p.Storage.PresignGet(ctx, v.ProcessedKey(), p.URLTTL)
		if err != nil {
			return err
		}
		if container, err = p.Instagram.CreateReel(ctx, url, caption, v.Song); err != nil {
			return err
		}
	} else {
		items, err := p.prepareItems(ctx, post)
		if err != nil {
			return err
		}
		if container, err = p.Instagram.CreateCarousel(ctx, items, caption); err != nil {
			return err
		}
	}
	if err := p.Videos.SetContainer(ctx, v.ID, container); err != nil {
		return err
	}
	return &domain.SnoozeError{For: containerPoll, Reason: "Instagram is preparing the video"}
}

// prepareItems returns the containers of a carousel's videos once Instagram has
// prepared them all, and a SnoozeError until then.
func (p *Publishing) prepareItems(ctx context.Context, post []domain.Video) ([]string, error) {
	waiting := false
	for _, v := range post {
		if v.Instagram.ItemID != nil {
			continue // made by an earlier attempt
		}
		url, err := p.Storage.PresignGet(ctx, v.ProcessedKey(), p.URLTTL)
		if err != nil {
			return nil, err
		}
		item, err := p.Instagram.CreateCarouselItem(ctx, url)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", v.BoulderName, err)
		}
		if err := p.Videos.SetItem(ctx, v.ID, item); err != nil {
			return nil, err
		}
		waiting = true
	}
	var items []string
	for _, v := range post {
		if v.Instagram.ItemID == nil {
			continue // just created
		}
		status, detail, err := p.Instagram.ContainerStatus(ctx, *v.Instagram.ItemID)
		if err != nil {
			return nil, err
		}
		var failure error
		switch status {
		case ContainerFinished:
			items = append(items, *v.Instagram.ItemID)
		case ContainerInProgress:
			waiting = true
			if t := v.Instagram.ItemCreatedAt; t != nil && time.Since(*t) > containerMaxWait {
				failure = fmt.Errorf("%s: Instagram took too long to prepare the video", v.BoulderName)
			}
		default:
			failure = fmt.Errorf("%s: Instagram could not use the video (%s): %s", v.BoulderName, status, detail)
		}
		if failure != nil {
			// Items are never published on their own, so new ones are safe.
			return nil, errors.Join(failure, p.Videos.ClearContainer(ctx, post[0].ID))
		}
	}
	if waiting {
		return nil, &domain.SnoozeError{For: containerPoll, Reason: "Instagram is preparing the videos"}
	}
	return items, nil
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
