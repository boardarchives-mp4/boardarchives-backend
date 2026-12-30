// Package config reads the configuration from environment variables.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"boardarchives-backend/internal/gateway/instagram"
	"boardarchives-backend/internal/gateway/mailer"
	"boardarchives-backend/internal/gateway/storage"
	"boardarchives-backend/internal/usecase"
)

type Config struct {
	Production  bool
	DatabaseURL string
	Secret      []byte
	SiteURL     string

	// API
	Addr               string
	AllowedOrigins     []string
	TrustedProxies     []string
	SecureCookie       bool
	SessionTTL         time.Duration
	TurnstileSecret    string
	TurnstileHostnames []string
	UploadURLTTL       time.Duration
	UploadDeadline     time.Duration
	PreviewURLTTL      time.Duration

	// Worker
	ProcessConcurrency int
	ProcessTimeout     time.Duration
	TempDir            string
	SMTP               mailer.SMTP
	Retention          usecase.Retention

	Storage      storage.Config
	StorageLimit int64            // bytes
	Instagram    instagram.Config // UserID is empty when not configured
}

// Turnstile's test secrets, which accept (or refuse) every token.
const turnstileTestPrefix = "0000000000000000000000000000000AA"

type loader struct{ errs []error }

func (l *loader) fail(key, format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf("%s: %s", key, fmt.Sprintf(format, args...)))
}

func (l *loader) str(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func (l *loader) required(key string) string {
	v := l.str(key, "")
	if v == "" {
		l.fail(key, "is required")
	}
	return v
}

func (l *loader) list(key, fallback string) []string {
	var out []string
	for _, v := range strings.Split(l.str(key, fallback), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (l *loader) duration(key string, fallback time.Duration) time.Duration {
	v := l.str(key, "")
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		l.fail(key, "must be a duration such as 90m or 12h")
	}
	return d
}

func (l *loader) days(key string, fallback int) time.Duration {
	return time.Duration(l.integer(key, fallback)) * 24 * time.Hour
}

func (l *loader) integer(key string, fallback int) int {
	v := l.str(key, "")
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		l.fail(key, "must be a positive whole number")
	}
	return n
}

// Load reads and checks everything at once, so that a mistake shows at startup
// rather than on the first request that needs the value.
func Load() (Config, error) {
	l := &loader{}
	c := Config{
		DatabaseURL: l.required("DATABASE_URL"),
		SiteURL:     strings.TrimRight(l.required("SITE_URL"), "/"),

		Addr:            l.str("ADDR", ":8080"),
		TrustedProxies:  l.list("TRUSTED_PROXIES", ""),
		SessionTTL:      l.duration("SESSION_TTL", 12*time.Hour),
		TurnstileSecret: l.required("TURNSTILE_SECRET_KEY"),
		UploadURLTTL:    l.duration("UPLOAD_URL_TTL", time.Hour),
		UploadDeadline:  l.duration("UPLOAD_DEADLINE", 3*time.Hour),
		PreviewURLTTL:   l.duration("PREVIEW_URL_TTL", 15*time.Minute),

		ProcessConcurrency: l.integer("PROCESS_CONCURRENCY", 1),
		ProcessTimeout:     l.duration("PROCESS_TIMEOUT", 45*time.Minute),
		TempDir:            l.str("TEMP_DIR", os.TempDir()),
		SMTP: mailer.SMTP{
			Host: l.str("SMTP_HOST", ""), Port: l.str("SMTP_PORT", "587"),
			Username: l.str("SMTP_USERNAME", ""), Password: os.Getenv("SMTP_PASSWORD"),
			From: l.str("SMTP_FROM", ""),
		},
		Retention: usecase.Retention{
			RejectedFiles:  l.days("RETENTION_REJECTED_FILES_DAYS", 30),
			PublishedFiles: l.days("RETENTION_PUBLISHED_FILES_DAYS", 30),
			FailedFiles:    l.days("RETENTION_FAILED_FILES_DAYS", 30),
			UploaderData:   l.days("RETENTION_UPLOADER_DATA_DAYS", 180),
			TakedownData:   l.days("RETENTION_TAKEDOWN_DATA_DAYS", 180),
		},
		Storage: storage.Config{
			Endpoint: l.required("S3_ENDPOINT"), PublicEndpoint: l.str("S3_PUBLIC_ENDPOINT", ""),
			Region: l.str("S3_REGION", "auto"), Bucket: l.required("S3_BUCKET"),
			AccessKeyID: l.required("S3_ACCESS_KEY_ID"), SecretAccessKey: l.required("S3_SECRET_ACCESS_KEY"),
		},
		StorageLimit: int64(l.integer("STORAGE_LIMIT_MB", 10_000)) * 1_000_000,
		Instagram: instagram.Config{
			Login:      instagram.Login(l.str("INSTAGRAM_LOGIN", string(instagram.LoginFacebook))),
			APIVersion: l.str("INSTAGRAM_API_VERSION", "v27.0"),
			UserID:     l.str("INSTAGRAM_USER_ID", ""),
			AppID:      l.str("META_APP_ID", ""),
			AppSecret:  l.str("META_APP_SECRET", ""),
		},
	}

	switch env := l.str("APP_ENV", "production"); env {
	case "production":
		c.Production = true
	case "development":
	default:
		l.fail("APP_ENV", "must be production or development, not %q", env)
	}
	c.SecureCookie = c.Production || l.str("COOKIE_SECURE", "true") != "false"

	site, err := url.Parse(c.SiteURL)
	if c.SiteURL != "" && (err != nil || site.Host == "" || site.Path != "" || (site.Scheme != "https" && site.Scheme != "http")) {
		l.fail("SITE_URL", "must be an origin such as https://example.com")
	} else if c.SiteURL != "" {
		c.AllowedOrigins = l.list("ALLOWED_ORIGINS", site.Scheme+"://"+site.Host)
		c.TurnstileHostnames = l.list("TURNSTILE_HOSTNAMES", site.Hostname())
	}
	if strings.HasSuffix(c.TurnstileSecret, turnstileTestPrefix) {
		if c.Production {
			l.fail("TURNSTILE_SECRET_KEY", "is a test key, which disables the protection")
		}
		c.TurnstileHostnames = nil // test keys answer with a made-up hostname
	}

	secret := l.required("APP_SECRET")
	if c.Secret, err = base64.StdEncoding.DecodeString(secret); secret != "" && (err != nil || len(c.Secret) < 32) {
		l.fail("APP_SECRET", "must be at least 32 random bytes in base64 (openssl rand -base64 32)")
	}
	for _, p := range c.TrustedProxies {
		_, err1 := netip.ParseAddr(p)
		_, err2 := netip.ParsePrefix(p)
		if err1 != nil && err2 != nil {
			l.fail("TRUSTED_PROXIES", "%q is not an IP address or range", p)
		}
	}
	if c.UploadDeadline < c.UploadURLTTL {
		l.fail("UPLOAD_DEADLINE", "must not be shorter than UPLOAD_URL_TTL")
	}
	if c.SMTP.Host != "" && c.SMTP.From == "" {
		l.fail("SMTP_FROM", "is required with SMTP_HOST")
	}
	switch c.Instagram.Login {
	case instagram.LoginFacebook, instagram.LoginInstagram:
	default:
		l.fail("INSTAGRAM_LOGIN", "must be facebook or instagram")
	}
	return c, errors.Join(l.errs...)
}
