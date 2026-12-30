// Package integration tests the application against a real PostgreSQL, with the
// other services faked. Every HTTP answer is checked against openapi.yaml.
//
// Set TEST_DATABASE_URL to a server where databases can be created.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/repository/postgres"
	"boardarchives-backend/internal/secure"
	"boardarchives-backend/internal/transport/httpapi"
	"boardarchives-backend/internal/usecase"
	"boardarchives-backend/internal/worker"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const origin = "https://site.test"

// ---- Fakes -------------------------------------------------------------------

type fakeStorage struct {
	mu    sync.Mutex
	files map[string]int64
}

func (f *fakeStorage) put(key string, size int64) { f.mu.Lock(); f.files[key] = size; f.mu.Unlock() }
func (f *fakeStorage) count() int                 { f.mu.Lock(); defer f.mu.Unlock(); return len(f.files) }

func (f *fakeStorage) PresignPut(_ context.Context, key, ct string, _ int64, ttl time.Duration) (usecase.PresignedPut, error) {
	return usecase.PresignedPut{URL: "https://r2.test/" + key, Headers: map[string]string{"Content-Type": ct}, ExpiresAt: time.Now().Add(ttl)}, nil
}
func (f *fakeStorage) PresignGet(_ context.Context, key string, _ time.Duration) (string, error) {
	return "https://r2.test/" + key, nil
}
func (f *fakeStorage) Size(_ context.Context, key string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n, ok := f.files[key]; ok {
		return n, nil
	}
	return 0, domain.ErrFileMissing
}
func (f *fakeStorage) Download(ctx context.Context, key, path string) error {
	if _, err := f.Size(ctx, key); err != nil {
		return err
	}
	return os.WriteFile(path, nil, 0o600)
}
func (f *fakeStorage) Upload(_ context.Context, key, _, _ string) error { f.put(key, 1); return nil }
func (f *fakeStorage) Delete(_ context.Context, keys ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range keys {
		delete(f.files, k)
	}
	return nil
}

type fakeMedia struct {
	err  error
	size int64 // of each output
}

func (m *fakeMedia) Probe(context.Context, string) (usecase.MediaInfo, error) {
	return usecase.MediaInfo{Duration: 12500 * time.Millisecond, Width: 720, Height: 1280, FrameRate: 30}, m.err
}
func (m *fakeMedia) Transcode(_ context.Context, _, out string, _ usecase.MediaInfo) error {
	if m.err != nil {
		return m.err
	}
	return os.WriteFile(out, make([]byte, m.size), 0o600)
}
func (m *fakeMedia) Preview(_ context.Context, _, out string) error {
	return os.WriteFile(out, make([]byte, m.size), 0o600)
}

type fakeCaptcha struct{}

func (fakeCaptcha) Verify(_ context.Context, token, _ string) error {
	if token == "bad" {
		return domain.ErrCaptchaFailed
	}
	return nil
}

type fakeMailer struct {
	err  error
	sent []usecase.Email
}

func (m *fakeMailer) Send(_ context.Context, e usecase.Email) error {
	if m.err == nil {
		m.sent = append(m.sent, e)
	}
	return m.err
}

// fakeInstagram behaves like the real one: a container is published at most once.
type fakeInstagram struct {
	used, total  int
	status       usecase.ContainerStatus
	containers   int
	items        int
	itemStatus   usecase.ContainerStatus
	carousel     []string
	song         *domain.Song
	posts        []usecase.InstagramMedia
	loseAnswer   bool // publish, but fail to answer
	failMedia    bool
	refreshCalls int
}

func (f *fakeInstagram) Quota(context.Context) (int, int, error) { return f.used, f.total, nil }
func (f *fakeInstagram) CreateCarouselItem(context.Context, string) (string, error) {
	f.items++
	f.itemStatus = usecase.ContainerInProgress
	return fmt.Sprintf("item%d", f.items), nil
}
func (f *fakeInstagram) CreateCarousel(_ context.Context, items []string, _ string) (string, error) {
	f.carousel = items
	return f.CreateReel(context.Background(), "", "", nil)
}
func (f *fakeInstagram) SearchSongs(_ context.Context, q string) ([]domain.Song, error) {
	return []domain.Song{{ID: "1", Title: "One " + q, Artist: "A", Duration: time.Minute, PreviewURL: "https://cdn.test/1"}}, nil
}
func (f *fakeInstagram) Song(_ context.Context, id string) (domain.Song, error) {
	if len(id) > 1 {
		return domain.Song{}, domain.ErrNotFound
	}
	return domain.Song{ID: id, Title: "Song " + id, Artist: "A"}, nil
}
func (f *fakeInstagram) CreateReel(_ context.Context, _, _ string, song *domain.Song) (string, error) {
	f.containers++
	f.song = song
	f.status = usecase.ContainerInProgress
	return "container", nil
}
func (f *fakeInstagram) ContainerStatus(_ context.Context, id string) (usecase.ContainerStatus, string, error) {
	if strings.HasPrefix(id, "item") {
		return f.itemStatus, "", nil
	}
	return f.status, "", nil
}
func (f *fakeInstagram) Publish(context.Context, string) (string, error) {
	if f.status != usecase.ContainerFinished {
		return "", errors.New("container is not ready")
	}
	f.status = usecase.ContainerPublished
	f.posts = append(f.posts, usecase.InstagramMedia{ID: "media", URL: "https://www.instagram.com/reel/CODE123/", Shortcode: "CODE123", Caption: "Nice", PublishedAt: time.Now()})
	if f.loseAnswer {
		return "", errors.New("timeout")
	}
	return "media", nil
}
func (f *fakeInstagram) Media(context.Context, string) (usecase.InstagramMedia, error) {
	if f.failMedia {
		return usecase.InstagramMedia{}, errors.New("timeout")
	}
	return f.posts[0], nil
}
func (f *fakeInstagram) RecentMedia(context.Context) ([]usecase.InstagramMedia, error) {
	return append([]usecase.InstagramMedia{{ID: "old", Caption: "Nice", PublishedAt: time.Now().Add(-24 * time.Hour)}}, f.posts...), nil
}
func (f *fakeInstagram) RefreshToken(_ context.Context, cur string) (usecase.InstagramToken, error) {
	f.refreshCalls++
	at := time.Now().Add(60 * 24 * time.Hour)
	return usecase.InstagramToken{Value: cur + "+", ExpiresAt: &at}, nil
}

// ---- Environment -------------------------------------------------------------

type env struct {
	t       *testing.T
	ctx     context.Context
	sql     *pgx.Conn
	db      *postgres.DB
	handler http.Handler
	spec    routers.Router

	storage   *fakeStorage
	media     *fakeMedia
	mailer    *fakeMailer
	instagram *fakeInstagram

	auth        *usecase.Auth
	maintenance *usecase.Maintenance
	uploads     *usecase.Uploads
	songs       *usecase.Songs
	processing  *usecase.Processing
	worker      *worker.Worker
	handlers    map[domain.JobKind]worker.Handler
	cookie      *http.Cookie
}

func setup(t *testing.T) *env {
	t.Helper()
	server := os.Getenv("TEST_DATABASE_URL")
	if server == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	t.Parallel()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := pgx.Connect(ctx, server)
	must(err)
	name := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	_, err = root.Exec(ctx, "CREATE DATABASE "+name)
	must(err)
	u, err := url.Parse(server)
	must(err)
	u.Path = "/" + name
	db, err := postgres.Open(ctx, u.String())
	must(err)
	_, err = db.Migrate(ctx)
	must(err)
	conn, err := pgx.Connect(ctx, u.String())
	must(err)
	t.Cleanup(func() {
		conn.Close(ctx)
		db.Close()
		root.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		root.Close(ctx)
	})

	e := &env{t: t, ctx: ctx, sql: conn, db: db, storage: &fakeStorage{files: map[string]int64{}},
		media: &fakeMedia{}, mailer: &fakeMailer{}, instagram: &fakeInstagram{total: 50}}
	keys, err := secure.NewKeys(bytes.Repeat([]byte{7}, 32))
	must(err)
	videos, jobs, takedowns := postgres.Videos{DB: db}, postgres.Jobs{DB: db}, postgres.Takedowns{DB: db}
	limiter := postgres.RateLimiter{DB: db}
	guard := usecase.Guard{Limiter: limiter, Hasher: keys}
	e.auth = &usecase.Auth{Moderators: postgres.Moderators{DB: db}, Sessions: postgres.Sessions{DB: db},
		Passwords: secure.Argon2id{}, Guard: guard, SessionTTL: time.Hour}
	e.uploads = &usecase.Uploads{Tx: db, Boards: postgres.Boards{DB: db}, Videos: videos, Jobs: jobs, Storage: e.storage,
		Captcha: fakeCaptcha{}, Guard: guard, Songs: e.instagram, URLTTL: time.Hour, Deadline: 2 * time.Hour, StorageLimit: 1_000_000}
	e.songs = &usecase.Songs{Catalog: e.instagram, Guard: guard}
	api := &httpapi.API{
		Uploads:    e.uploads,
		Songs:      e.songs,
		Moderation: &usecase.Moderation{Tx: db, Videos: videos, Jobs: jobs, Storage: e.storage, Songs: e.instagram, PreviewTTL: time.Minute},
		Takedowns:  &usecase.Takedowns{Tx: db, Takedowns: takedowns, Videos: videos, Jobs: jobs, Captcha: fakeCaptcha{}, Guard: guard},
		Auth:       e.auth, Ping: db.Ping, AllowedOrigins: []string{origin}, SecureCookie: true,
	}
	e.handler, err = api.Router()
	must(err)

	day := 24 * time.Hour
	e.maintenance = &usecase.Maintenance{Tx: db, Videos: videos, Takedowns: takedowns, Moderators: e.auth.Moderators,
		Sessions: e.auth.Sessions, Jobs: jobs, Limiter: limiter, Storage: e.storage, Mailer: e.mailer, Instagram: e.instagram,
		Tokens:    postgres.InstagramTokens{DB: db, Cipher: keys},
		Retention: usecase.Retention{PublishedFiles: 30 * day, FailedFiles: 30 * day, UploaderData: 180 * day, TakedownData: 180 * day},
		SiteURL:   origin}
	e.processing = &usecase.Processing{Tx: db, Videos: videos, Storage: e.storage, Media: e.media, TempDir: t.TempDir(), Timeout: time.Minute, StorageLimit: 1_000_000}
	publishing := &usecase.Publishing{Videos: videos, Storage: e.storage, Instagram: e.instagram, URLTTL: time.Hour}
	e.worker = &worker.Worker{Tx: db, Jobs: jobs, Lease: time.Minute}
	e.handlers = map[domain.JobKind]worker.Handler{
		domain.JobProcess:     {Kind: domain.JobProcess, Run: e.processing.Run, GiveUp: e.processing.GiveUp},
		domain.JobPublish:     {Kind: domain.JobPublish, Run: publishing.Run, GiveUp: publishing.GiveUp},
		domain.JobDeleteFiles: {Kind: domain.JobDeleteFiles, Run: e.maintenance.DeleteFiles},
	}

	doc, err := openapi3.NewLoader().LoadFromFile("../../openapi.yaml")
	must(err)
	doc.Servers = openapi3.Servers{{URL: origin + "/v1"}}
	e.spec, err = gorillamux.NewRouter(doc)
	must(err)
	return e
}

type object = map[string]any

// call sends a request, checks the answer against openapi.yaml and returns it.
func (e *env) call(method, path string, body any, want int, headers ...string) object {
	e.t.Helper()
	out, _ := e.callFull(method, path, body, want, headers...)
	return out
}

func (e *env) callFull(method, path string, body any, want int, headers ...string) (object, *http.Response) {
	e.t.Helper()
	res := e.send(method, path, body, headers...)
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		e.t.Fatalf("%s %s: got %d, want %d: %s", method, path, res.StatusCode, want, raw)
	}
	req := httptest.NewRequest(method, origin+"/v1"+path, nil)
	route, params, err := e.spec.FindRoute(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	err = openapi3filter.ValidateResponse(e.ctx, &openapi3filter.ResponseValidationInput{
		RequestValidationInput: &openapi3filter.RequestValidationInput{Request: req, PathParams: params, Route: route},
		Status:                 res.StatusCode, Header: res.Header, Body: io.NopCloser(bytes.NewReader(raw)),
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	})
	if err != nil {
		e.t.Fatalf("%s %s does not follow openapi.yaml: %v", method, path, err)
	}
	var out object
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			e.t.Fatal(err)
		}
	}
	return out, res
}

func (e *env) send(method, path string, body any, headers ...string) *http.Response {
	var r io.Reader
	if s, ok := body.(string); ok {
		r = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, origin+"/v1"+path, r)
	req.Header.Set("Origin", origin)
	if e.cookie != nil {
		req.AddCookie(e.cookie)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, req)
	return w.Result()
}

const password = "correct horse battery"

func (e *env) login() {
	e.t.Helper()
	if _, err := e.auth.CreateModerator(e.ctx, "Mod@Site.test", "Mod", password); err != nil {
		e.t.Fatal(err)
	}
	_, res := e.callFull("POST", "/auth/login", object{"email": "mod@site.test", "password": password}, 200)
	e.cookie = res.Cookies()[0]
}

func newVideo() object {
	return object{"content_type": "video/mp4", "size_bytes": 1000, "boulder_name": "Burden", "grade": "8C+/V16", "board_id": "kilterboard", "angle": 40}
}

func submission(videos ...object) object {
	return object{"instagram_username": "alex.climbs", "videos": videos, "turnstile_token": "ok", "consent": true}
}

type upload struct{ id, token, submission string }

func (e *env) submit() upload {
	e.t.Helper()
	out := e.call("POST", "/uploads", submission(newVideo()), 201)
	return upload{out["videos"].([]any)[0].(object)["video_id"].(string), out["upload_token"].(string), out["submission_id"].(string)}
}

func (e *env) complete(u upload, want int) object {
	e.t.Helper()
	return e.call("POST", "/uploads/"+u.id+"/complete", nil, want, "X-Upload-Token", u.token)
}

// pendingReview brings a video to the review queue.
func (e *env) pendingReview() upload {
	e.t.Helper()
	u := e.submit()
	e.storage.put("originals/"+u.id, 1000)
	e.complete(u, 202)
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "pending_review")
	return u
}

// approve approves the submission of a single video.
func (e *env) approve(u upload, caption string) object {
	e.t.Helper()
	return e.call("POST", "/moderation/submissions/"+u.submission+"/approve", object{"video_ids": []string{u.id}, "caption": caption}, 202)
}

// work makes the queued jobs due and runs one.
func (e *env) work(kind domain.JobKind) {
	e.t.Helper()
	e.exec(`UPDATE jobs SET run_at = now() WHERE status = 'queued'`)
	worked, err := e.worker.RunOne(e.ctx, e.handlers[kind])
	if err != nil || !worked {
		e.t.Fatalf("%s: worked=%v %v", kind, worked, err)
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.sql.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) scalar(sql string, args ...any) (n int) {
	e.t.Helper()
	if err := e.sql.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) wantStatus(id, want string) {
	e.t.Helper()
	var got string
	var lastError *string
	if err := e.sql.QueryRow(e.ctx, `SELECT status, last_error FROM videos WHERE id = $1`, id).Scan(&got, &lastError); err != nil {
		e.t.Fatal(err)
	}
	if got != want {
		msg := ""
		if lastError != nil {
			msg = *lastError
		}
		e.t.Fatalf("status is %s (%s), want %s", got, msg, want)
	}
}
