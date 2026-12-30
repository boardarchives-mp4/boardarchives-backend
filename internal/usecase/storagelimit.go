package usecase

import (
	"context"
	"log/slog"

	"boardarchives-backend/internal/domain"
)

// estimatedStorage is what a video is expected to take before it is processed:
// the original, plus about as much for the converted file and the preview.
func estimatedStorage(originalBytes int64) int64 { return 2 * originalBytes }

// reserveStorage makes room for extra bytes, or returns domain.ErrStorageFull.
// It must run in the transaction that records them: others wait until it ends,
// so that two requests cannot both take the last free space.
func reserveStorage(ctx context.Context, videos VideoRepository, extra, limit int64) error {
	used, err := videos.LockStorage(ctx)
	if err != nil || extra <= 0 {
		return err
	}
	if used+extra > limit {
		slog.WarnContext(ctx, "storage limit reached", "used_bytes", used, "requested_bytes", extra, "limit_bytes", limit)
		return domain.ErrStorageFull
	}
	return nil
}
