package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"boardarchives-backend/internal/domain"
)

// Songs searches the songs that can be added to a Reel.
type Songs struct {
	Catalog SongCatalog // nil when not available
	Guard   Guard
}

// Search returns the trending songs when the query is empty.
func (s *Songs) Search(ctx context.Context, query, ip string) ([]domain.Song, error) {
	if s.Catalog == nil {
		return nil, domain.ErrSongsUnavailable
	}
	query = strings.TrimSpace(query)
	if utf8.RuneCountInString(query) > domain.MaxSongQueryLength {
		e := &domain.ValidationError{}
		e.Add("q", fmt.Sprintf("must be at most %d characters", domain.MaxSongQueryLength))
		return nil, e
	}
	if err := s.Guard.hit(ctx, "songs", ipBucket(ip), LimitSongsPerIP); err != nil {
		return nil, err
	}
	return s.Catalog.SearchSongs(ctx, query)
}

// findSong looks a song up, so that its title is Instagram's and not whatever
// the client sent. A song that cannot be used is a validation error.
func findSong(ctx context.Context, catalog SongCatalog, id string) (*domain.Song, error) {
	invalid := func(msg string) error {
		e := &domain.ValidationError{}
		e.Add("song_id", msg)
		return e
	}
	if catalog == nil {
		return nil, invalid("cannot be used: songs are not available")
	}
	if !domain.ValidSongID(id) {
		return nil, invalid("is not a known song")
	}
	song, err := catalog.Song(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, invalid("is not a known song, or is no longer available")
	}
	if err != nil {
		return nil, err
	}
	return &song, nil
}
