// Package usecase implements what the application does. It reaches the outside
// world only through the interfaces of this file.
package usecase

import (
	"context"
	"time"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

// Transactor runs fn in one database transaction. Repositories called with the
// context given to fn take part in it.
type Transactor interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error) error
}

type BoardRepository interface {
	List(ctx context.Context) ([]domain.Board, error)
}

// Cursor is the position of the last item of a page.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

// VideoRepository methods that change a status do so atomically. They return
// domain.ErrInvalidState when the video is not in the expected status.
type VideoRepository interface {
	CreateSubmission(ctx context.Context, s domain.Submission, videos []domain.Video) error
	Get(ctx context.Context, id uuid.UUID) (domain.Video, error)
	List(ctx context.Context, status domain.VideoStatus, after *Cursor, limit int) ([]domain.Video, error)
	FindByShortcode(ctx context.Context, shortcode string) (*uuid.UUID, error)

	StartProcessing(ctx context.Context, id uuid.UUID) error
	FinishProcessing(ctx context.Context, id uuid.UUID, info MediaInfo) error
	FailProcessing(ctx context.Context, id uuid.UUID, reason string) error
	RetryProcessing(ctx context.Context, id uuid.UUID) error

	// ListSubmission returns the videos of a submission in order.
	ListSubmission(ctx context.Context, submissionID uuid.UUID) ([]domain.Video, error)
	// LockSubmission is ListSubmission, but keeps the videos from changing
	// until the current transaction ends.
	LockSubmission(ctx context.Context, submissionID uuid.UUID) ([]domain.Video, error)
	// Approve makes one post of the videos. The first one identifies it.
	Approve(ctx context.Context, ids []uuid.UUID, moderatorID uuid.UUID, caption string, song *domain.Song) error
	Reject(ctx context.Context, id, moderatorID uuid.UUID, reason string, note *string) error

	// ListPost returns the videos of a post in order.
	ListPost(ctx context.Context, postID uuid.UUID) ([]domain.Video, error)
	// The methods below take the ID of a post, and change all its videos when
	// they change the status.
	StartPublishing(ctx context.Context, id uuid.UUID) error
	// SetItem takes the ID of a video.
	SetItem(ctx context.Context, id uuid.UUID, containerID string) error
	SetContainer(ctx context.Context, id uuid.UUID, containerID string) error
	// ClearContainer also forgets the items.
	ClearContainer(ctx context.Context, id uuid.UUID) error
	SetPublishRequested(ctx context.Context, id uuid.UUID) error
	SetMediaID(ctx context.Context, id uuid.UUID, mediaID string) error
	KnownMediaIDs(ctx context.Context, ids []string) (map[string]bool, error)
	FinishPublishing(ctx context.Context, id uuid.UUID, url, shortcode string) error
	FailPublishing(ctx context.Context, id uuid.UUID, reason string) error
	RetryPublishing(ctx context.Context, id uuid.UUID) error

	Remove(ctx context.Context, id uuid.UUID) error
	ExpireUploads(ctx context.Context) ([]uuid.UUID, error)
	MarkFilesDeleted(ctx context.Context, id uuid.UUID) error
	// LockStorage returns the bytes counted in the storage limit, and makes
	// other callers wait until the current transaction ends.
	LockStorage(ctx context.Context) (used int64, err error)
	SetStoredBytes(ctx context.Context, id uuid.UUID, n int64) error
	ListPurgeable(ctx context.Context, r Retention) ([]uuid.UUID, error)
	AnonymizeSubmissions(ctx context.Context, olderThan time.Duration) (int64, error)

	// ClaimReviewNotifications returns videos awaiting review that moderators
	// were not told about, and marks them as notified.
	ClaimReviewNotifications(ctx context.Context) ([]domain.Video, error)
	ReleaseReviewNotifications(ctx context.Context, ids []uuid.UUID) error
}

type TakedownRepository interface {
	Create(ctx context.Context, t domain.Takedown) error
	Get(ctx context.Context, id uuid.UUID) (domain.Takedown, error)
	List(ctx context.Context, status domain.TakedownStatus, after *Cursor, limit int) ([]domain.Takedown, error)
	Resolve(ctx context.Context, id, moderatorID uuid.UUID, status domain.TakedownStatus, videoID *uuid.UUID, note *string) error
	Anonymize(ctx context.Context, olderThan time.Duration) (int64, error)
	ClaimNotifications(ctx context.Context) ([]domain.Takedown, error)
	ReleaseNotifications(ctx context.Context, ids []uuid.UUID) error
}

type ModeratorRepository interface {
	Create(ctx context.Context, m domain.Moderator) error
	GetByEmail(ctx context.Context, email string) (domain.Moderator, error)
	List(ctx context.Context) ([]domain.Moderator, error)
	// SetPassword and SetDisabled(true) also end the moderator's sessions.
	SetPassword(ctx context.Context, email, hash string) error
	SetDisabled(ctx context.Context, email string, disabled bool) error
}

type SessionRepository interface {
	Create(ctx context.Context, tokenHash []byte, moderatorID uuid.UUID, ttl time.Duration) error
	// GetModerator ignores expired sessions and disabled moderators.
	GetModerator(ctx context.Context, tokenHash []byte) (domain.Moderator, error)
	Delete(ctx context.Context, tokenHash []byte) error
	DeleteExpired(ctx context.Context) error
}

type JobQueue interface {
	// Enqueue does nothing if the video already has an active job of this kind.
	Enqueue(ctx context.Context, kind domain.JobKind, videoID uuid.UUID) error
	// Claim returns nil when no job is due.
	Claim(ctx context.Context, kind domain.JobKind, lease time.Duration) (*domain.Job, error)
	Extend(ctx context.Context, job domain.Job, lease time.Duration) error
	Done(ctx context.Context, job domain.Job) error
	Retry(ctx context.Context, job domain.Job, after time.Duration, reason string) error
	// Snooze is Retry without using up the attempt.
	Snooze(ctx context.Context, job domain.Job, after time.Duration, reason string) error
	Fail(ctx context.Context, job domain.Job, reason string) error
	DeleteFinished(ctx context.Context, olderThan time.Duration) error
}

type RateLimiter interface {
	// Hit counts one event and returns *domain.RateLimitError over the limit.
	Hit(ctx context.Context, key string, limit Limit) error
	Reset(ctx context.Context, key string) error
	DeleteExpired(ctx context.Context) error
}

type InstagramToken struct {
	Value     string
	ExpiresAt *time.Time // nil when it never expires
}

type InstagramTokenRepository interface {
	Get(ctx context.Context) (InstagramToken, error)
	Save(ctx context.Context, t InstagramToken) error
}

type PresignedPut struct {
	URL       string
	Headers   map[string]string
	ExpiresAt time.Time
}

type Storage interface {
	PresignPut(ctx context.Context, key, contentType string, size int64, ttl time.Duration) (PresignedPut, error)
	PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error)
	// Size returns domain.ErrFileMissing when there is no such object.
	Size(ctx context.Context, key string) (int64, error)
	Download(ctx context.Context, key, path string) error
	Upload(ctx context.Context, key, path, contentType string) error
	// Delete succeeds for keys that do not exist.
	Delete(ctx context.Context, keys ...string) error
}

type MediaInfo struct {
	Duration      time.Duration
	Width, Height int // as displayed, after rotation
	FrameRate     float64
	HasAudio      bool
	HDR           bool
}

type MediaTool interface {
	// Probe returns a *domain.PermanentError when the file is not a video.
	Probe(ctx context.Context, path string) (MediaInfo, error)
	Transcode(ctx context.Context, in, out string, info MediaInfo) error
	Preview(ctx context.Context, in, out string) error
}

type Captcha interface {
	// Verify returns domain.ErrCaptchaFailed when the token is refused.
	Verify(ctx context.Context, token, ip string) error
}

type Email struct {
	To            []string
	Subject, Body string
}

type Mailer interface {
	Send(ctx context.Context, m Email) error
}

type ContainerStatus string

const (
	ContainerInProgress ContainerStatus = "IN_PROGRESS"
	ContainerFinished   ContainerStatus = "FINISHED"
	ContainerPublished  ContainerStatus = "PUBLISHED"
	ContainerExpired    ContainerStatus = "EXPIRED"
	ContainerError      ContainerStatus = "ERROR"
)

type InstagramMedia struct {
	ID, URL, Shortcode, Caption string
	PublishedAt                 time.Time
}

type Instagram interface {
	// Quota returns how many posts were published in the current window, and
	// the maximum.
	Quota(ctx context.Context) (used, total int, err error)
	// CreateReel takes an optional song.
	CreateReel(ctx context.Context, videoURL, caption string, song *domain.Song) (containerID string, err error)
	CreateCarouselItem(ctx context.Context, videoURL string) (containerID string, err error)
	// CreateCarousel needs its items to be finished.
	CreateCarousel(ctx context.Context, items []string, caption string) (containerID string, err error)
	// ContainerStatus also returns Instagram's explanation, if any.
	ContainerStatus(ctx context.Context, containerID string) (ContainerStatus, string, error)
	Publish(ctx context.Context, containerID string) (mediaID string, err error)
	Media(ctx context.Context, mediaID string) (InstagramMedia, error)
	// RecentMedia lists the account's latest posts.
	RecentMedia(ctx context.Context) ([]InstagramMedia, error)
	RefreshToken(ctx context.Context, current string) (InstagramToken, error)
}

type SongCatalog interface {
	// SearchSongs returns the trending songs when the query is empty.
	SearchSongs(ctx context.Context, query string) ([]domain.Song, error)
	// Song returns domain.ErrNotFound when the song does not exist.
	Song(ctx context.Context, id string) (domain.Song, error)
}

// Hasher makes keyed hashes, for values that must be compared but not readable
// in the database, such as IP addresses.
type Hasher interface {
	Hash(value string) []byte
}

type PasswordHasher interface {
	Hash(password string) (string, error)
	Verify(password, hash string) bool
}
