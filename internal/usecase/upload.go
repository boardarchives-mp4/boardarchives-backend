package usecase

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

type Uploads struct {
	Tx      Transactor
	Boards  BoardRepository
	Videos  VideoRepository
	Jobs    JobQueue
	Storage Storage
	Captcha Captcha
	Guard   Guard
	Songs   SongCatalog // nil when not available

	URLTTL   time.Duration // validity of the signed upload URLs
	Deadline time.Duration // time to complete an upload before it expires

	StorageLimit int64 // bytes, for all videos together
}

type NewVideo struct {
	ContentType string
	SizeBytes   int64
	BoulderName string
	Grade       string // optional
	BoardID     string
	Angle       *int
}

type CreateUpload struct {
	InstagramUsername string // optional
	Videos            []NewVideo
	SongID            string // optional, for a single video
	Message           string
	TurnstileToken    string
	Consent           bool
	IP                string
}

type CreatedVideo struct {
	ID     uuid.UUID
	Upload PresignedPut
}

type CreatedUpload struct {
	SubmissionID uuid.UUID
	Token        string
	Videos       []CreatedVideo
}

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9._]{1,30}$`)

func (u *Uploads) ListBoards(ctx context.Context) ([]domain.Board, error) {
	return u.Boards.List(ctx)
}

func (u *Uploads) Create(ctx context.Context, in CreateUpload) (CreatedUpload, error) {
	var out CreatedUpload
	boards, err := u.Boards.List(ctx)
	if err != nil {
		return out, err
	}
	// Validate before the captcha: its token is single-use, so the uploader
	// would need a new one to correct a mistake.
	if err := in.validate(boards); err != nil {
		return out, err
	}
	if err := u.Guard.hit(ctx, "upload", ipBucket(in.IP), LimitUploadsPerIP); err != nil {
		return out, err
	}
	var song *domain.Song
	if id := optional(in.SongID); id != nil {
		if song, err = findSong(ctx, u.Songs, *id); err != nil {
			return out, err
		}
	}
	if err := u.Captcha.Verify(ctx, in.TurnstileToken, in.IP); err != nil {
		return out, err
	}

	token, tokenHash := newToken()
	now := time.Now()
	sub := domain.Submission{
		ID:                newID(),
		InstagramUsername: optional(in.InstagramUsername),
		Message:           optional(in.Message),
		UploadTokenHash:   tokenHash,
		ConsentAt:         now,
		ConsentIPHash:     u.Guard.Hasher.Hash(in.IP),
	}
	out.SubmissionID, out.Token = sub.ID, token

	var reserved int64
	videos := make([]domain.Video, len(in.Videos))
	for i, v := range in.Videos {
		videos[i] = domain.Video{
			ID:              newID(),
			SubmissionID:    sub.ID,
			ContentType:     v.ContentType,
			SizeBytes:       v.SizeBytes,
			StoredBytes:     estimatedStorage(v.SizeBytes),
			BoulderName:     strings.TrimSpace(v.BoulderName),
			Grade:           optional(v.Grade),
			Board:           domain.BoardRef{ID: v.BoardID},
			Angle:           v.Angle,
			Song:            song,
			UploadExpiresAt: now.Add(u.Deadline),
		}
		reserved += videos[i].StoredBytes
		put, err := u.Storage.PresignPut(ctx, videos[i].OriginalKey(), v.ContentType, v.SizeBytes, u.URLTTL)
		if err != nil {
			return CreatedUpload{}, err
		}
		out.Videos = append(out.Videos, CreatedVideo{ID: videos[i].ID, Upload: put})
	}
	err = u.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := reserveStorage(ctx, u.Videos, reserved, u.StorageLimit); err != nil {
			return err
		}
		return u.Videos.CreateSubmission(ctx, sub, videos)
	})
	if err != nil {
		return CreatedUpload{}, err
	}
	return out, nil
}

func (in *CreateUpload) validate(boards []domain.Board) error {
	byID := make(map[string]domain.Board, len(boards))
	for _, b := range boards {
		byID[b.ID] = b
	}
	e := &domain.ValidationError{}
	if optional(in.InstagramUsername) != nil && !usernamePattern.MatchString(in.InstagramUsername) {
		e.Add("instagram_username", "must be 1 to 30 letters, digits, dots or underscores, without the @")
	}
	if utf8.RuneCountInString(in.Message) > domain.MaxMessageLength {
		e.Add("message", fmt.Sprintf("must be at most %d characters", domain.MaxMessageLength))
	}
	checkCaptchaToken(e, in.TurnstileToken)
	if !in.Consent {
		e.Add("consent", "must be true")
	}
	if n := len(in.Videos); n < 1 || n > domain.MaxVideosPerSubmission {
		e.Add("videos", fmt.Sprintf("must contain 1 to %d videos", domain.MaxVideosPerSubmission))
		return e
	}
	if len(in.Videos) > 1 && optional(in.SongID) != nil {
		e.Add("song_id", "is only possible with a single video")
	}
	tooLarge := false
	for i, v := range in.Videos {
		field := func(name string) string { return fmt.Sprintf("videos[%d].%s", i, name) }
		if v.ContentType != "video/mp4" && v.ContentType != "video/quicktime" {
			e.Add(field("content_type"), "must be video/mp4 or video/quicktime")
		}
		if v.SizeBytes < 1 {
			e.Add(field("size_bytes"), "must be at least 1")
		}
		tooLarge = tooLarge || v.SizeBytes > domain.MaxVideoBytes
		if n := utf8.RuneCountInString(v.BoulderName); strings.TrimSpace(v.BoulderName) == "" || n > domain.MaxBoulderNameLength {
			e.Add(field("boulder_name"), fmt.Sprintf("must be 1 to %d characters", domain.MaxBoulderNameLength))
		}
		if optional(v.Grade) != nil && !domain.ValidGrade(v.Grade) {
			e.Add(field("grade"), "is not a known grade")
		}
		if b, ok := byID[v.BoardID]; !ok {
			e.Add(field("board_id"), "is not a known board")
		} else if msg := b.CheckAngle(v.Angle); msg != "" {
			e.Add(field("angle"), msg)
		}
	}
	if err := e.OrNil(); err != nil {
		return err
	}
	if tooLarge {
		return domain.ErrFileTooLarge
	}
	return nil
}

// Status returns a video to the holder of its upload token.
func (u *Uploads) Status(ctx context.Context, id uuid.UUID, token, ip string) (domain.Video, error) {
	if err := u.Guard.hit(ctx, "status", ipBucket(ip), LimitStatusPerIP); err != nil {
		return domain.Video{}, err
	}
	return u.authorize(ctx, id, token)
}

func (u *Uploads) authorize(ctx context.Context, id uuid.UUID, token string) (domain.Video, error) {
	if token == "" {
		return domain.Video{}, domain.ErrUnauthorized
	}
	v, err := u.Videos.Get(ctx, id)
	if err != nil {
		return domain.Video{}, err
	}
	if subtle.ConstantTimeCompare(hashToken(token), v.UploadTokenHash) != 1 {
		return domain.Video{}, domain.ErrUnauthorized
	}
	return v, nil
}

// Complete checks the uploaded file and queues its processing.
func (u *Uploads) Complete(ctx context.Context, id uuid.UUID, token, ip string) (domain.Video, error) {
	if err := u.Guard.hit(ctx, "status", ipBucket(ip), LimitStatusPerIP); err != nil {
		return domain.Video{}, err
	}
	v, err := u.authorize(ctx, id, token)
	if err != nil {
		return v, err
	}
	switch {
	case v.Status == domain.StatusExpired:
		return v, domain.ErrUploadExpired
	case v.Status != domain.StatusPendingUpload:
		return v, nil // already completed
	case time.Now().After(v.UploadExpiresAt):
		return v, domain.ErrUploadExpired
	}

	size, err := u.Storage.Size(ctx, v.OriginalKey())
	if err != nil {
		return v, err
	}
	if size != v.SizeBytes {
		return v, domain.ErrFileSizeDiffers
	}

	err = u.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := u.Videos.StartProcessing(ctx, id); err != nil {
			return err
		}
		return u.Jobs.Enqueue(ctx, domain.JobProcess, id)
	})
	if err != nil && err != domain.ErrInvalidState {
		return v, err
	}
	// ErrInvalidState: a concurrent call completed it, or it just expired.
	v, err = u.Videos.Get(ctx, id)
	if err == nil && (v.Status == domain.StatusExpired || v.Status == domain.StatusPendingUpload) {
		err = domain.ErrUploadExpired
	}
	return v, err
}

func checkCaptchaToken(e *domain.ValidationError, token string) {
	if token == "" || len(token) > domain.MaxTurnstileTokenLength {
		e.Add("turnstile_token", fmt.Sprintf("must be 1 to %d characters", domain.MaxTurnstileTokenLength))
	}
}

// newToken returns a random secret and the hash to store. The secret has 256
// bits of entropy, so a fast hash is enough.
func newToken() (string, []byte) {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	t := base64.RawURLEncoding.EncodeToString(b)
	return t, hashToken(t)
}

func hashToken(t string) []byte {
	h := sha256.Sum256([]byte(t))
	return h[:]
}

// newID returns a time-ordered UUID, so that videos of a submission keep their
// order in the review queue.
func newID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}
