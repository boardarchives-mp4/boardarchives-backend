// Command worker runs the background jobs. It needs ffmpeg and ffprobe.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"boardarchives-backend/internal/config"
	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/gateway/ffmpeg"
	"boardarchives-backend/internal/gateway/instagram"
	"boardarchives-backend/internal/gateway/mailer"
	"boardarchives-backend/internal/gateway/storage"
	"boardarchives-backend/internal/repository/postgres"
	"boardarchives-backend/internal/secure"
	"boardarchives-backend/internal/usecase"
	"boardarchives-backend/internal/worker"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("worker stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			return err
		}
	}
	keys, err := secure.NewKeys(cfg.Secret)
	if err != nil {
		return err
	}
	db, err := postgres.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	files := storage.New(cfg.Storage)
	videos, jobs := postgres.Videos{DB: db}, postgres.Jobs{DB: db}

	maintenance := &usecase.Maintenance{Tx: db, Videos: videos, Takedowns: postgres.Takedowns{DB: db},
		Moderators: postgres.Moderators{DB: db}, Sessions: postgres.Sessions{DB: db}, Jobs: jobs,
		Limiter: postgres.RateLimiter{DB: db}, Storage: files, Mailer: mailer.Log{},
		Retention: cfg.Retention, SiteURL: cfg.SiteURL}
	if cfg.SMTP.Host != "" {
		maintenance.Mailer = cfg.SMTP
	} else {
		slog.Warn("SMTP is not configured: moderators get no email")
	}

	processing := &usecase.Processing{Tx: db, Videos: videos, Storage: files, Media: ffmpeg.Tool{},
		TempDir: cfg.TempDir, Timeout: cfg.ProcessTimeout, StorageLimit: cfg.StorageLimit}
	w := &worker.Worker{Tx: db, Jobs: jobs, Poll: 2 * time.Second, Lease: 2 * time.Minute,
		Handlers: []worker.Handler{
			{Kind: domain.JobProcess, Concurrency: cfg.ProcessConcurrency, Run: processing.Run, GiveUp: processing.GiveUp},
			{Kind: domain.JobDeleteFiles, Run: maintenance.DeleteFiles},
		},
		Tasks: []worker.Task{
			{Name: "expire uploads", Every: time.Minute, Run: maintenance.ExpireUploads},
			{Name: "notify moderators", Every: 5 * time.Minute, Run: maintenance.Notify},
			{Name: "purge", Every: time.Hour, Run: maintenance.Purge},
		},
	}

	if cfg.Instagram.UserID != "" {
		tokens := postgres.InstagramTokens{DB: db, Cipher: keys}
		ig := instagram.New(cfg.Instagram, tokens)
		maintenance.Instagram, maintenance.Tokens = ig, tokens
		publishing := &usecase.Publishing{Videos: videos, Storage: files, Instagram: ig, URLTTL: time.Hour}
		// One at a time: see jobs_one_publishing in the database schema.
		w.Handlers = append(w.Handlers, worker.Handler{Kind: domain.JobPublish, Run: publishing.Run, GiveUp: publishing.GiveUp})
		w.Tasks = append(w.Tasks, worker.Task{Name: "refresh Instagram token", Every: 12 * time.Hour, Run: maintenance.RefreshToken})
	} else {
		slog.Warn("Instagram is not configured: approved videos wait in the queue")
	}

	slog.Info("worker started")
	w.Run(ctx)
	return nil
}
