// Command api serves the HTTP API.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"boardarchives-backend/internal/config"
	"boardarchives-backend/internal/gateway/instagram"
	"boardarchives-backend/internal/gateway/storage"
	"boardarchives-backend/internal/gateway/turnstile"
	"boardarchives-backend/internal/repository/postgres"
	"boardarchives-backend/internal/secure"
	"boardarchives-backend/internal/transport/httpapi"
	"boardarchives-backend/internal/usecase"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		slog.Error("api stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	cfg, err := config.Load()
	if err != nil {
		return err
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
	captcha := turnstile.New(cfg.TurnstileSecret, cfg.TurnstileHostnames)
	guard := usecase.Guard{Limiter: postgres.RateLimiter{DB: db}, Hasher: keys}
	videos, jobs := postgres.Videos{DB: db}, postgres.Jobs{DB: db}

	var songs usecase.SongCatalog // stays nil when Instagram has none to offer
	if cfg.Instagram.SupportsSongs() {
		songs = instagram.New(cfg.Instagram, postgres.InstagramTokens{DB: db, Cipher: keys})
	} else {
		slog.Warn("songs are disabled: they need INSTAGRAM_USER_ID and INSTAGRAM_LOGIN=facebook")
	}

	api := &httpapi.API{
		Songs: &usecase.Songs{Catalog: songs, Guard: guard},
		Uploads: &usecase.Uploads{Tx: db, Boards: postgres.Boards{DB: db}, Videos: videos, Jobs: jobs, Storage: files,
			Captcha: captcha, Guard: guard, Songs: songs, URLTTL: cfg.UploadURLTTL, Deadline: cfg.UploadDeadline, StorageLimit: cfg.StorageLimit},
		Moderation: &usecase.Moderation{Tx: db, Videos: videos, Jobs: jobs, Storage: files, Songs: songs, PreviewTTL: cfg.PreviewURLTTL},
		Takedowns: &usecase.Takedowns{Tx: db, Takedowns: postgres.Takedowns{DB: db}, Videos: videos, Jobs: jobs,
			Captcha: captcha, Guard: guard},
		Auth: &usecase.Auth{Moderators: postgres.Moderators{DB: db}, Sessions: postgres.Sessions{DB: db},
			Passwords: secure.Argon2id{}, Guard: guard, SessionTTL: cfg.SessionTTL},
		Ping:           db.Ping,
		AllowedOrigins: cfg.AllowedOrigins,
		TrustedProxies: cfg.TrustedProxies,
		SecureCookie:   cfg.SecureCookie,
	}
	handler, err := api.Router()
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.Addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute}

	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	slog.Info("api listening", "addr", cfg.Addr)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}
