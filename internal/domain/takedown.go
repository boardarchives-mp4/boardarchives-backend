package domain

import (
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

type TakedownStatus string

const (
	TakedownOpen     TakedownStatus = "open"
	TakedownRemoved  TakedownStatus = "removed"
	TakedownDeclined TakedownStatus = "declined"
)

func (s TakedownStatus) Valid() bool {
	return s == TakedownOpen || s == TakedownRemoved || s == TakedownDeclined
}

const (
	MaxTakedownURLLength     = 500
	MaxTakedownDetailsLength = 2000
	MaxTakedownNoteLength    = 1000
)

var takedownReasons = map[string]bool{
	"i_am_in_the_video": true, "copyright": true, "harassment": true,
	"illegal_content": true, "other": true,
}

func ValidTakedownReason(r string) bool { return takedownReasons[r] }

type Takedown struct {
	ID           uuid.UUID
	Status       TakedownStatus
	VideoID      *uuid.UUID
	InstagramURL string
	Shortcode    *string
	Reason       string
	Details      *string
	ContactEmail *string
	CreatedAt    time.Time
	ResolvedAt   *time.Time
}

var shortcodePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{5,64}$`)

// IsInstagramURL tells whether raw is an http(s) link to Instagram.
func IsInstagramURL(raw string) bool {
	_, ok := parseInstagramURL(raw)
	return ok
}

func parseInstagramURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	ok := host == "instagram.com" || strings.HasSuffix(host, ".instagram.com") ||
		host == "instagr.am" || host == "www.instagr.am"
	return u, ok
}

// InstagramShortcode extracts the post's shortcode from any form of link:
// /p/X, /reel/X, /reels/X, /tv/X, optionally after a username, with any query.
// Shortcodes are case-sensitive.
func InstagramShortcode(raw string) (string, bool) {
	u, ok := parseInstagramURL(raw)
	if !ok {
		return "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i < len(parts)-1 && i < 2; i++ {
		switch strings.ToLower(parts[i]) {
		case "p", "reel", "reels", "tv":
			if shortcodePattern.MatchString(parts[i+1]) {
				return parts[i+1], true
			}
		}
	}
	return "", false
}
