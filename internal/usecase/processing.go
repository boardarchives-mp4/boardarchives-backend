package usecase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"boardarchives-backend/internal/domain"

	"github.com/google/uuid"
)

// Processing turns an uploaded file into what Instagram accepts.
type Processing struct {
	Tx      Transactor
	Videos  VideoRepository
	Storage Storage
	Media   MediaTool
	TempDir string
	Timeout time.Duration

	StorageLimit int64 // bytes, for all videos together
}

// Run is safe to repeat: outputs overwrite those of an earlier attempt.
func (p *Processing) Run(ctx context.Context, job domain.Job) error {
	v, err := p.Videos.Get(ctx, job.VideoID)
	if err != nil {
		return err
	}
	if v.Status != domain.StatusProcessing {
		return nil // an earlier attempt finished it
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()

	dir, err := os.MkdirTemp(p.TempDir, "video-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	original, processed, preview := filepath.Join(dir, "original"), filepath.Join(dir, "processed.mp4"), filepath.Join(dir, "preview.mp4")

	if err := p.Storage.Download(ctx, v.OriginalKey(), original); err != nil {
		if errors.Is(err, domain.ErrFileMissing) {
			return domain.Permanent("the uploaded file is no longer in storage")
		}
		return err
	}
	in, err := p.Media.Probe(ctx, original)
	if err != nil {
		return err
	}
	switch {
	case in.Duration < domain.MinReelDuration:
		return domain.Permanent("the video lasts %.1f s, Instagram requires at least %.0f s", in.Duration.Seconds(), domain.MinReelDuration.Seconds())
	case in.Duration > domain.MaxReelDuration:
		return domain.Permanent("the video lasts %.0f min, Instagram accepts at most %.0f min", in.Duration.Minutes(), domain.MaxReelDuration.Minutes())
	}
	if err := p.Media.Transcode(ctx, original, processed, in); err != nil {
		return err
	}
	out, err := p.Media.Probe(ctx, processed)
	if err != nil {
		return err
	}
	if err := p.Media.Preview(ctx, processed, preview); err != nil {
		return err
	}
	if err := p.recordStorage(ctx, v, processed, preview); err != nil {
		if errors.Is(err, domain.ErrStorageFull) {
			// Converting again would not help. A moderator can retry it later.
			return domain.Permanent("the storage is full, retry once older files are deleted")
		}
		return err
	}
	if err := p.Storage.Upload(ctx, v.ProcessedKey(), processed, "video/mp4"); err != nil {
		return err
	}
	if err := p.Storage.Upload(ctx, v.PreviewKey(), preview, "video/mp4"); err != nil {
		return err
	}
	err = p.Videos.FinishProcessing(ctx, v.ID, out)
	if errors.Is(err, domain.ErrInvalidState) {
		return nil
	}
	return err
}

// recordStorage replaces the estimate made at submission with the real sizes,
// before the files are sent.
func (p *Processing) recordStorage(ctx context.Context, v domain.Video, paths ...string) error {
	total := v.SizeBytes
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		total += info.Size()
	}
	return p.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := reserveStorage(ctx, p.Videos, total-v.StoredBytes, p.StorageLimit); err != nil {
			return err
		}
		return p.Videos.SetStoredBytes(ctx, v.ID, total)
	})
}

func (p *Processing) GiveUp(ctx context.Context, id uuid.UUID, reason string) error {
	return p.Videos.FailProcessing(ctx, id, reason)
}
