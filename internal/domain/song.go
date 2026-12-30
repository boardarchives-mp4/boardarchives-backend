package domain

import (
	"regexp"
	"time"
)

const MaxSongQueryLength = 100

// Song is a track of Instagram's catalog.
type Song struct {
	ID     string
	Title  string
	Artist string

	// Only in search results. The URLs expire, and are empty if there is none.
	Duration   time.Duration
	CoverURL   string
	PreviewURL string
}

var songIDPattern = regexp.MustCompile(`^[0-9]{1,30}$`)

func ValidSongID(id string) bool { return songIDPattern.MatchString(id) }
