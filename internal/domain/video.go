// Package domain holds the entities and rules of the application. It depends on
// nothing but the standard library and uuid.
package domain

import (
	"time"

	"github.com/google/uuid"
)

type VideoStatus string

const (
	StatusPendingUpload    VideoStatus = "pending_upload"
	StatusProcessing       VideoStatus = "processing"
	StatusPendingReview    VideoStatus = "pending_review"
	StatusApproved         VideoStatus = "approved"
	StatusPublishing       VideoStatus = "publishing"
	StatusPublished        VideoStatus = "published"
	StatusRejected         VideoStatus = "rejected"
	StatusExpired          VideoStatus = "expired"
	StatusProcessingFailed VideoStatus = "processing_failed"
	StatusPublishingFailed VideoStatus = "publishing_failed"
	StatusRemoved          VideoStatus = "removed"
)

func (s VideoStatus) Valid() bool {
	switch s {
	case StatusPendingUpload, StatusProcessing, StatusPendingReview, StatusApproved,
		StatusPublishing, StatusPublished, StatusRejected, StatusExpired,
		StatusProcessingFailed, StatusPublishingFailed, StatusRemoved:
		return true
	}
	return false
}

// UploaderStatus is the simplified status shown to the uploader.
func (s VideoStatus) UploaderStatus() string {
	switch s {
	case StatusPendingReview, StatusApproved, StatusPublishing, StatusPublishingFailed:
		return "in_review"
	case StatusProcessingFailed:
		return "failed"
	default:
		return string(s)
	}
}

const (
	MaxVideoBytes           = 300_000_000
	MaxVideosPerSubmission  = 20
	MaxMessageLength        = 500
	MaxBoulderNameLength    = 200
	MaxCaptionLength        = 2200
	MaxRejectionNoteLength  = 1000
	MaxTurnstileTokenLength = 2048

	// Instagram refuses captions over these limits.
	MaxCaptionHashtags = 30
	MaxCaptionMentions = 20
)

// Limits Instagram sets on Reels published through its API.
const (
	MinReelDuration = 3 * time.Second
	MaxReelDuration = 15 * time.Minute
)

type Submission struct {
	ID                uuid.UUID
	InstagramUsername *string // nil if not given
	Message           *string
	UploadTokenHash   []byte
	ConsentAt         time.Time
	ConsentIPHash     []byte
}

type BoardRef struct {
	ID   string
	Name string
}

type Video struct {
	ID           uuid.UUID
	SubmissionID uuid.UUID
	Status       VideoStatus
	ContentType  string
	SizeBytes    int64
	StoredBytes  int64 // what its files count for in the storage limit
	BoulderName  string
	Grade        *string // nil if not given
	Board        BoardRef
	Angle        *int
	Song         *Song      // nil for none; only for a video posted alone
	PostID       *uuid.UUID // first video of its Instagram post, nil until approved

	// Copied from the submission.
	InstagramUsername *string // nil if not given
	Message           *string
	UploadTokenHash   []byte

	UploadExpiresAt time.Time
	DurationSeconds *float64
	Width           *int
	Height          *int
	ProcessedAt     *time.Time
	FilesDeletedAt  *time.Time

	Caption         *string
	ReviewedBy      *uuid.UUID
	ReviewedAt      *time.Time
	RejectionReason *string
	RejectionNote   *string
	LastError       *string

	Instagram InstagramState

	CreatedAt time.Time
	UpdatedAt time.Time
}

// InstagramState tracks publishing progress, so that a retry resumes where the
// previous attempt stopped instead of posting twice. It is kept on the first
// video of a post, except for the item and the URL, which every video has.
type InstagramState struct {
	ItemID             *string // the video's own container, in a carousel
	ItemCreatedAt      *time.Time
	ContainerID        *string
	ContainerCreatedAt *time.Time
	PublishRequestedAt *time.Time
	MediaID            *string
	URL                *string
}

// Storage keys are derived from the ID. Each kind of file has its own prefix so
// that bucket lifecycle rules can target it.
func (v *Video) OriginalKey() string  { return "originals/" + v.ID.String() }
func (v *Video) ProcessedKey() string { return "processed/" + v.ID.String() + ".mp4" }
func (v *Video) PreviewKey() string   { return "previews/" + v.ID.String() + ".mp4" }

func (v *Video) HasPreview() bool { return v.ProcessedAt != nil && v.FilesDeletedAt == nil }

var grades = map[string]bool{
	"4/V0": true, "5/V1": true, "5+/V2": true, "6A/V3": true, "6A+/V3": true,
	"6B/V4": true, "6B+/V4": true, "6C/V5": true, "6C+/V5": true, "7A/V6": true,
	"7A+/V7": true, "7B/V8": true, "7B+/V8": true, "7C/V9": true, "7C+/V10": true,
	"8A/V11": true, "8A+/V12": true, "8B/V13": true, "8B+/V14": true, "8C/V15": true,
	"8C+/V16": true,
}

func ValidGrade(g string) bool { return grades[g] }

var rejectionReasons = map[string]bool{
	"off_topic": true, "low_quality": true, "privacy": true, "harassment": true,
	"copyright": true, "illegal_content": true, "spam": true, "other": true,
}

func ValidRejectionReason(r string) bool { return rejectionReasons[r] }
