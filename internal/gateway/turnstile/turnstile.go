// Package turnstile verifies Cloudflare Turnstile tokens.
package turnstile

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"boardarchives-backend/internal/domain"
)

const DefaultURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

type Verifier struct {
	URL       string
	Secret    string
	Hostnames []string // accepted hostnames; empty accepts any
	Client    *http.Client
}

func New(secret string, hostnames []string) *Verifier {
	return &Verifier{DefaultURL, secret, hostnames, &http.Client{Timeout: 10 * time.Second}}
}

func (v *Verifier) Verify(ctx context.Context, token, ip string) error {
	form := url.Values{"secret": {v.Secret}, "response": {token}}
	if ip != "" {
		form.Set("remoteip", ip)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, v.URL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := v.Client.Do(req)
	if err != nil {
		return fmt.Errorf("turnstile: %w", err)
	}
	defer res.Body.Close()
	var body struct {
		Success    bool     `json:"success"`
		Hostname   string   `json:"hostname"`
		ErrorCodes []string `json:"error-codes"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&body); err != nil {
		return fmt.Errorf("turnstile: status %d: %w", res.StatusCode, err)
	}
	if !body.Success {
		for _, c := range body.ErrorCodes {
			// These are our fault or Cloudflare's, not the visitor's.
			if c == "invalid-input-secret" || c == "missing-input-secret" || c == "internal-error" {
				return fmt.Errorf("turnstile: %s", c)
			}
		}
		return domain.ErrCaptchaFailed
	}
	if len(v.Hostnames) > 0 && !slices.Contains(v.Hostnames, body.Hostname) {
		slog.WarnContext(ctx, "turnstile token from another hostname", "hostname", body.Hostname)
		return domain.ErrCaptchaFailed
	}
	return nil
}
