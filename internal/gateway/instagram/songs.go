package instagram

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"
)

var _ usecase.SongCatalog = (*Client)(nil)

// SupportsSongs tells whether Instagram's Audio API can be used: it does not
// exist for accounts that log in directly.
func (c Config) SupportsSongs() bool { return c.UserID != "" && c.Login == LoginFacebook }

type audio struct {
	ID         string `json:"audio_id"`
	Title      string `json:"title"`
	Artist     string `json:"display_artist"`
	DurationMS int64  `json:"duration_in_ms"`
	CoverURL   string `json:"cover_artwork_thumbnail_uri"`
	PreviewURL string `json:"download_url"`
}

func (a audio) convert() domain.Song {
	return domain.Song{ID: a.ID, Title: a.Title, Artist: a.Artist, CoverURL: a.CoverURL, PreviewURL: a.PreviewURL,
		Duration: time.Duration(a.DurationMS) * time.Millisecond}
}

func (c *Client) SearchSongs(ctx context.Context, query string) ([]domain.Song, error) {
	params := url.Values{"audio_type": {"music"}, "user_id": {c.cfg.UserID}}
	if query != "" {
		params.Set("search_query", query)
	}
	var out struct {
		Audio []audio `json:"audio"`
	}
	if err := c.call(ctx, http.MethodGet, "/ig_audio", params, &out); err != nil {
		return nil, err
	}
	songs := make([]domain.Song, len(out.Audio))
	for i, a := range out.Audio {
		songs[i] = a.convert()
	}
	return songs, nil
}

// Code of requests with an invalid parameter, among which an unknown ID.
const codeInvalidParameter = 100

func (c *Client) Song(ctx context.Context, id string) (domain.Song, error) {
	var out audio
	err := c.call(ctx, http.MethodGet, "/"+url.PathEscape(id), url.Values{"user_id": {c.cfg.UserID}}, &out)
	var e *apiError
	if errors.As(err, &e) && e.Code == codeInvalidParameter {
		return domain.Song{}, domain.ErrNotFound
	}
	if err == nil && out.ID == "" {
		return domain.Song{}, domain.ErrNotFound // the ID of something else
	}
	return out.convert(), err
}
