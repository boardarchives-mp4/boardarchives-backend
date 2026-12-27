// Package worker runs the background jobs and the recurring tasks.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"

	"github.com/google/uuid"
)

type Handler struct {
	Kind        domain.JobKind
	Concurrency int
	Run         func(context.Context, domain.Job) error
	// GiveUp records on the video that the job will not be retried. Optional.
	GiveUp func(ctx context.Context, videoID uuid.UUID, reason string) error
}

type Task struct {
	Name  string
	Every time.Duration
	Run   func(context.Context) error
}

type Worker struct {
	Tx       usecase.Transactor
	Jobs     usecase.JobQueue
	Handlers []Handler
	Tasks    []Task
	Poll     time.Duration // wait when no job is due
	Lease    time.Duration // a job not renewed for this long is taken over
}

const cleanupTimeout = 10 * time.Second

// Run blocks until ctx is cancelled and the current jobs are released.
func (w *Worker) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, h := range w.Handlers {
		for range max(h.Concurrency, 1) {
			wg.Go(func() { w.consume(ctx, h) })
		}
	}
	for _, t := range w.Tasks {
		wg.Go(func() { repeat(ctx, t) })
	}
	wg.Wait()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (w *Worker) consume(ctx context.Context, h Handler) {
	for ctx.Err() == nil {
		worked, err := w.RunOne(ctx, h)
		if err != nil && ctx.Err() == nil {
			slog.Error("job queue", "kind", h.Kind, "error", err)
		}
		if !worked || err != nil {
			sleep(ctx, w.Poll)
		}
	}
}

// RunOne runs the next due job, and reports whether there was one.
func (w *Worker) RunOne(ctx context.Context, h Handler) (bool, error) {
	job, err := w.Jobs.Claim(ctx, h.Kind, w.Lease)
	if err != nil || job == nil {
		return false, err
	}
	log := slog.With("kind", job.Kind, "video", job.VideoID, "attempt", job.Attempts)

	if job.Attempts > job.MaxAttempts {
		// Its worker died during the last attempt, maybe because of this job.
		err = domain.Permanent("the job was interrupted too many times")
	} else {
		start := time.Now()
		err = w.execute(ctx, h, *job)
		log = log.With("duration", time.Since(start).Round(time.Millisecond))
	}

	// Record the outcome even when shutting down.
	interrupted := ctx.Err() != nil
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	var snooze *domain.SnoozeError
	var permanent *domain.PermanentError
	switch {
	case err == nil:
		log.Info("job done")
		err = w.Jobs.Done(ctx, *job)
	case errors.As(err, &snooze):
		log.Info("job waiting", "for", snooze.For, "reason", snooze.Reason)
		err = w.Jobs.Snooze(ctx, *job, snooze.For, snooze.Reason)
	case interrupted:
		log.Info("job interrupted by shutdown")
		err = w.Jobs.Snooze(ctx, *job, 0, "interrupted by shutdown")
	case errors.As(err, &permanent) || job.Attempts >= job.MaxAttempts:
		log.Error("job failed", "error", err)
		reason := err.Error()
		err = w.Tx.WithinTx(ctx, func(ctx context.Context) error {
			if err := w.Jobs.Fail(ctx, *job, reason); err != nil {
				return err
			}
			if h.GiveUp == nil {
				return nil
			}
			if err := h.GiveUp(ctx, job.VideoID, reason); !errors.Is(err, domain.ErrInvalidState) {
				return err
			}
			return nil
		})
	default:
		log.Warn("job will be retried", "in", job.Backoff(), "error", err)
		err = w.Jobs.Retry(ctx, *job, job.Backoff(), err.Error())
	}
	if errors.Is(err, domain.ErrInvalidState) {
		log.Warn("job was taken over by another worker")
		err = nil
	}
	return true, err
}

// execute runs the job while renewing its lease, and stops it if the lease is lost.
func (w *Worker) execute(ctx context.Context, h Handler, job domain.Job) (err error) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			sleep(ctx, w.Lease/3)
			if ctx.Err() != nil {
				return
			}
			if err := w.Jobs.Extend(ctx, job, w.Lease); errors.Is(err, domain.ErrInvalidState) {
				cancel()
			}
		}
	})
	defer wg.Wait()
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("job panicked", "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal error: %v", r)
		}
	}()
	return h.Run(ctx, job)
}

func repeat(ctx context.Context, t Task) {
	for ctx.Err() == nil {
		if err := t.Run(ctx); err != nil && ctx.Err() == nil {
			slog.Error("recurring task", "task", t.Name, "error", err)
		}
		sleep(ctx, t.Every)
	}
}
