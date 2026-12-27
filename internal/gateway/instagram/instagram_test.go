package instagram

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"boardarchives-backend/internal/usecase"
)

type fixedToken struct{}

func (fixedToken) Get(context.Context) (usecase.InstagramToken, error) {
	return usecase.InstagramToken{Value: "SECRET"}, nil
}
func (fixedToken) Save(context.Context, usecase.InstagramToken) error { return nil }

func client(t *testing.T, login Login, answers map[string]string) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		a, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		}
		if !strings.Contains(r.URL.Path, "access_token") && r.Form.Get("access_token") != "SECRET" {
			t.Error("no access token")
		}
		if strings.Contains(a, `"error"`) {
			w.WriteHeader(400)
		}
		io.WriteString(w, a)
	}))
	t.Cleanup(srv.Close)
	return NewWithBase(Config{Login: login, APIVersion: "v27.0", UserID: "42", AppID: "a", AppSecret: "b"}, fixedToken{}, srv.URL)
}

func TestCalls(t *testing.T) {
	ctx := context.Background()
	c := client(t, LoginFacebook, map[string]string{
		"GET /v27.0/42/content_publishing_limit": `{"data":[{"quota_usage":2,"config":{"quota_total":50,"quota_duration":86400}}]}`,
		"POST /v27.0/42/media":                   `{"id":"c1"}`,
		"GET /v27.0/c1":                          `{"status_code":"FINISHED","status":"Finished","id":"c1"}`,
		"POST /v27.0/42/media_publish":           `{"error":{"message":"limit","code":9,"error_subcode":2207042}}`,
		"GET /v27.0/m1":                          `{"id":"m1","permalink":"https://www.instagram.com/reel/ABCDE/","shortcode":"ABCDE","timestamp":"2026-12-01T10:00:00+0000"}`,
		"GET /v27.0/oauth/access_token":          `{"access_token":"new","expires_in":5183944}`,
	})
	if used, total, err := c.Quota(ctx); used != 2 || total != 50 || err != nil {
		t.Errorf("quota: %d/%d %v", used, total, err)
	}
	if id, err := c.CreateContainer(ctx, "https://x/v.mp4", "hi"); id != "c1" || err != nil {
		t.Errorf("container: %s %v", id, err)
	}
	if s, _, err := c.ContainerStatus(ctx, "c1"); s != usecase.ContainerFinished || err != nil {
		t.Errorf("status: %s %v", s, err)
	}
	if _, err := c.Publish(ctx, "c1"); !errors.Is(err, usecase.ErrInstagramQuota) {
		t.Errorf("publish: %v", err)
	}
	m, err := c.Media(ctx, "m1")
	if err != nil || m.Shortcode != "ABCDE" || m.PublishedAt.Year() != 2026 {
		t.Errorf("media: %+v %v", m, err)
	}
	tok, err := c.RefreshToken(ctx, "old")
	if err != nil || tok.Value != "new" || time.Until(*tok.ExpiresAt) < 59*24*time.Hour {
		t.Errorf("refresh: %v %v", tok.ExpiresAt, err)
	}
}

func TestRefreshWithInstagramLogin(t *testing.T) {
	c := client(t, LoginInstagram, map[string]string{"GET /refresh_access_token": `{"access_token":"new","expires_in":100}`})
	if tok, err := c.RefreshToken(context.Background(), "old"); err != nil || tok.Value != "new" {
		t.Errorf("%v", err)
	}
}

func TestErrorsHideTheToken(t *testing.T) {
	c := NewWithBase(Config{APIVersion: "v27.0", UserID: "42"}, fixedToken{}, "http://127.0.0.1:1")
	_, _, err := c.Quota(context.Background())
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("got %v", err)
	}
}
