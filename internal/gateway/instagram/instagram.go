// Package instagram publishes Reels and carousels with the Instagram API.
package instagram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"
)

// Login is how the access token was obtained, which decides the API host and
// how the token is refreshed.
type Login string

const (
	// LoginFacebook: an account linked to a Facebook Page.
	LoginFacebook Login = "facebook"
	// LoginInstagram: the account logs in directly.
	LoginInstagram Login = "instagram"
)

type Config struct {
	Login      Login
	APIVersion string // such as v27.0
	UserID     string // ID of the professional Instagram account
	AppID      string // LoginFacebook only, to refresh the token
	AppSecret  string
}

type Client struct {
	cfg    Config
	tokens usecase.InstagramTokenRepository
	base   string
	http   *http.Client
}

var _ usecase.Instagram = (*Client)(nil)

func New(cfg Config, tokens usecase.InstagramTokenRepository) *Client {
	base := "https://graph.facebook.com"
	if cfg.Login == LoginInstagram {
		base = "https://graph.instagram.com"
	}
	return NewWithBase(cfg, tokens, base)
}

// NewWithBase calls another host, for tests.
func NewWithBase(cfg Config, tokens usecase.InstagramTokenRepository, base string) *Client {
	return &Client{cfg, tokens, base, &http.Client{Timeout: 60 * time.Second}}
}

type apiError struct {
	Status  int    `json:"-"`
	Message string `json:"message"`
	Code    int    `json:"code"`
	Subcode int    `json:"error_subcode"`
	Title   string `json:"error_user_title"`
	Detail  string `json:"error_user_msg"`
}

func (e *apiError) Error() string {
	msg := e.Message
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return fmt.Sprintf("Instagram error %d/%d (HTTP %d): %s", e.Code, e.Subcode, e.Status, msg)
}

// Subcode Instagram returns once the account reached its daily limit.
const subcodeQuota = 2207042

func (c *Client) call(ctx context.Context, method, path string, params url.Values, out any) error {
	t, err := c.tokens.Get(ctx)
	if errors.Is(err, domain.ErrNotFound) {
		return errors.New("no Instagram access token: run \"admin instagram set-token\"")
	}
	if err != nil {
		return err
	}
	if params == nil {
		params = url.Values{}
	}
	params.Set("access_token", t.Value)
	return c.send(ctx, method, "/"+c.cfg.APIVersion+path, params, out)
}

func (c *Client) send(ctx context.Context, method, path string, params url.Values, out any) error {
	target, body := c.base+path, io.Reader(nil)
	if method == http.MethodPost {
		body = strings.NewReader(params.Encode())
	} else {
		target += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return errors.New("Instagram: cannot build the request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.http.Do(req)
	if err != nil {
		// url.Error prints the URL, which contains the access token.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("Instagram %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("Instagram %s %s: %w", method, path, err)
	}
	if res.StatusCode >= 300 {
		var wrapper struct {
			Error *apiError `json:"error"`
		}
		if json.Unmarshal(raw, &wrapper) != nil || wrapper.Error == nil {
			return fmt.Errorf("Instagram %s %s: HTTP %d", method, path, res.StatusCode)
		}
		wrapper.Error.Status = res.StatusCode
		if wrapper.Error.Subcode == subcodeQuota {
			return fmt.Errorf("%w: %s", usecase.ErrInstagramQuota, wrapper.Error)
		}
		return wrapper.Error
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("Instagram %s %s: %w", method, path, err)
	}
	return nil
}

// Quota asks Instagram for the limit instead of assuming one, because Meta
// changes it and its documentation gives several values.
func (c *Client) Quota(ctx context.Context) (used, total int, err error) {
	var out struct {
		Data []struct {
			Usage  int `json:"quota_usage"`
			Config struct {
				Total int `json:"quota_total"`
			} `json:"config"`
		} `json:"data"`
	}
	err = c.call(ctx, http.MethodGet, "/"+c.cfg.UserID+"/content_publishing_limit", url.Values{"fields": {"quota_usage,config"}}, &out)
	if err != nil {
		return 0, 0, err
	}
	if len(out.Data) == 0 || out.Data[0].Config.Total == 0 {
		return 0, 0, errors.New("Instagram did not return the publishing limit")
	}
	return out.Data[0].Usage, out.Data[0].Config.Total, nil
}

type idResponse struct {
	ID string `json:"id"`
}

func (r idResponse) get(err error) (string, error) {
	if err == nil && r.ID == "" {
		err = errors.New("Instagram returned no ID")
	}
	return r.ID, err
}

func (c *Client) createContainer(ctx context.Context, params url.Values) (string, error) {
	var out idResponse
	err := c.call(ctx, http.MethodPost, "/"+c.cfg.UserID+"/media", params, &out)
	return out.get(err)
}

func (c *Client) CreateReel(ctx context.Context, videoURL, caption string, song *domain.Song) (string, error) {
	params := url.Values{"media_type": {"REELS"}, "video_url": {videoURL}, "caption": {caption}, "share_to_feed": {"true"}}
	if song != nil {
		// Without volumes, the song and the video's own sound are mixed at full volume.
		audio, err := json.Marshal(map[string]string{"audio_id": song.ID})
		if err != nil {
			return "", err
		}
		params.Set("audio_configuration", string(audio))
	}
	return c.createContainer(ctx, params)
}

func (c *Client) CreateCarouselItem(ctx context.Context, videoURL string) (string, error) {
	return c.createContainer(ctx, url.Values{"media_type": {"VIDEO"}, "video_url": {videoURL}, "is_carousel_item": {"true"}})
}

func (c *Client) CreateCarousel(ctx context.Context, items []string, caption string) (string, error) {
	return c.createContainer(ctx, url.Values{"media_type": {"CAROUSEL"}, "children": {strings.Join(items, ",")}, "caption": {caption}})
}

func (c *Client) ContainerStatus(ctx context.Context, id string) (usecase.ContainerStatus, string, error) {
	var out struct {
		Code   usecase.ContainerStatus `json:"status_code"`
		Status string                  `json:"status"`
	}
	err := c.call(ctx, http.MethodGet, "/"+url.PathEscape(id), url.Values{"fields": {"status_code,status"}}, &out)
	return out.Code, out.Status, err
}

func (c *Client) Publish(ctx context.Context, containerID string) (string, error) {
	var out idResponse
	err := c.call(ctx, http.MethodPost, "/"+c.cfg.UserID+"/media_publish", url.Values{"creation_id": {containerID}}, &out)
	return out.get(err)
}

type media struct {
	ID        string `json:"id"`
	Permalink string `json:"permalink"`
	Shortcode string `json:"shortcode"`
	Caption   string `json:"caption"`
	Timestamp string `json:"timestamp"`
}

const mediaFields = "id,permalink,shortcode,caption,timestamp"

func (m media) convert() usecase.InstagramMedia {
	t, err := time.Parse("2006-01-02T15:04:05-0700", m.Timestamp)
	if err != nil {
		t, _ = time.Parse(time.RFC3339, m.Timestamp)
	}
	return usecase.InstagramMedia{ID: m.ID, URL: m.Permalink, Shortcode: m.Shortcode, Caption: m.Caption, PublishedAt: t}
}

func (c *Client) Media(ctx context.Context, id string) (usecase.InstagramMedia, error) {
	var out media
	err := c.call(ctx, http.MethodGet, "/"+url.PathEscape(id), url.Values{"fields": {mediaFields}}, &out)
	return out.convert(), err
}

func (c *Client) RecentMedia(ctx context.Context) ([]usecase.InstagramMedia, error) {
	var out struct {
		Data []media `json:"data"`
	}
	err := c.call(ctx, http.MethodGet, "/"+c.cfg.UserID+"/media", url.Values{"fields": {mediaFields}, "limit": {"50"}}, &out)
	items := make([]usecase.InstagramMedia, len(out.Data))
	for i, m := range out.Data {
		items[i] = m.convert()
	}
	return items, err
}

// RefreshToken exchanges a long-lived token for a new one, valid about 60 days.
func (c *Client) RefreshToken(ctx context.Context, current string) (usecase.InstagramToken, error) {
	path, params := "/refresh_access_token", url.Values{"grant_type": {"ig_refresh_token"}, "access_token": {current}}
	if c.cfg.Login == LoginFacebook {
		path = "/" + c.cfg.APIVersion + "/oauth/access_token"
		params = url.Values{"grant_type": {"fb_exchange_token"}, "client_id": {c.cfg.AppID},
			"client_secret": {c.cfg.AppSecret}, "fb_exchange_token": {current}}
	}
	var out struct {
		Token     string `json:"access_token"`
		ExpiresIn int64  `json:"expires_in"`
	}
	if err := c.send(ctx, http.MethodGet, path, params, &out); err != nil {
		return usecase.InstagramToken{}, err
	}
	if out.Token == "" {
		return usecase.InstagramToken{}, errors.New("Instagram returned no token")
	}
	t := usecase.InstagramToken{Value: out.Token}
	if out.ExpiresIn > 0 { // absent for tokens that never expire
		at := time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
		t.ExpiresAt = &at
	}
	return t, nil
}
