package domain

import (
	"testing"
	"time"
)

func TestInstagramShortcode(t *testing.T) {
	for raw, want := range map[string]string{
		"https://www.instagram.com/p/DAbc_12-x/":                      "DAbc_12-x",
		"https://instagram.com/reel/DAbc_12-x?igsh=abc&utm_source=qr": "DAbc_12-x",
		"https://m.instagram.com/reels/DAbc_12-x/#c":                  "DAbc_12-x",
		"http://instagr.am/p/DAbc_12-x":                               "DAbc_12-x",
		"https://www.instagram.com/some.user/reel/DAbc_12-x/":         "DAbc_12-x",
		"https://www.instagram.com/tv/DAbc_12-x/embed/":               "DAbc_12-x",
		"https://www.instagram.com/some.user/":                        "",
		"https://www.instagram.com/share/reel/xyz12345":               "xyz12345",
		"https://evilinstagram.com/p/DAbc_12-x/":                      "",
		"https://instagram.com.evil.com/p/DAbc_12-x/":                 "",
		"javascript://instagram.com/p/DAbc_12-x/":                     "",
	} {
		if got, _ := InstagramShortcode(raw); got != want {
			t.Errorf("%s: got %q, want %q", raw, got, want)
		}
	}
}

func TestBackoff(t *testing.T) {
	for attempts, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 4: 8 * time.Minute, 50: time.Hour} {
		if got := (Job{Attempts: attempts}).Backoff(); got != want {
			t.Errorf("attempt %d: got %s, want %s", attempts, got, want)
		}
	}
}
