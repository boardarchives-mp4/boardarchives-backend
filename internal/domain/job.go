package domain

import (
	"time"

	"github.com/google/uuid"
)

type JobKind string

const (
	JobProcess     JobKind = "process"
	JobPublish     JobKind = "publish"
	JobDeleteFiles JobKind = "delete_files"
)

type Job struct {
	ID          int64
	Kind        JobKind
	VideoID     uuid.UUID
	Attempts    int // includes the current one
	MaxAttempts int
}

// Backoff is the wait before the next attempt: 1, 2, 4… minutes, at most an hour.
func (j Job) Backoff() time.Duration {
	d := time.Minute << min(max(j.Attempts-1, 0), 6)
	return min(d, time.Hour)
}
