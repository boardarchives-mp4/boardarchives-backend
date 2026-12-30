package domain

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound        = errors.New("not found")
	ErrInvalidState    = errors.New("not allowed in the current status")
	ErrUnauthorized    = errors.New("credentials are missing or invalid")
	ErrBadCredentials  = errors.New("wrong email or password")
	ErrCaptchaFailed   = errors.New("turnstile verification failed")
	ErrFileTooLarge    = errors.New("file is over the size limit")
	ErrFileMissing     = errors.New("the uploaded file was not found")
	ErrFileSizeDiffers = errors.New("the uploaded file does not have the declared size")
	ErrUploadExpired   = errors.New("the upload has expired")
	ErrFilesDeleted    = errors.New("the stored files were already deleted")
	ErrStorageFull     = errors.New("the storage limit is reached")
	ErrAlreadyExists   = errors.New("already exists")

	ErrSongsUnavailable   = errors.New("songs are not available")
	ErrSubmissionNotReady = errors.New("videos of the submission are still being uploaded or processed")
)

type FieldError struct{ Field, Message string }

type ValidationError struct{ Fields []FieldError }

func (e *ValidationError) Error() string { return fmt.Sprintf("%d invalid field(s)", len(e.Fields)) }

func (e *ValidationError) Add(field, message string) {
	e.Fields = append(e.Fields, FieldError{field, message})
}

// OrNil avoids returning a typed nil as an error.
func (e *ValidationError) OrNil() error {
	if len(e.Fields) == 0 {
		return nil
	}
	return e
}

type RateLimitError struct{ RetryAfter time.Duration }

func (e *RateLimitError) Error() string { return "rate limit reached" }

// PermanentError marks a job failure that retrying cannot fix.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

func Permanent(format string, args ...any) error {
	return &PermanentError{fmt.Errorf(format, args...)}
}

// SnoozeError puts a job back in the queue without using up an attempt.
type SnoozeError struct {
	For    time.Duration
	Reason string
}

func (e *SnoozeError) Error() string { return "waiting: " + e.Reason }
