package integration

import (
	"sync"
	"testing"

	"boardarchives-backend/internal/domain"
)

const usedBytes = `SELECT coalesce(sum(stored_bytes), 0)::int FROM videos WHERE files_deleted_at IS NULL`

func (e *env) limitStorage(n int64) { e.uploads.StorageLimit, e.processing.StorageLimit = n, n }

func TestStorageLimit(t *testing.T) {
	e := setup(t)
	e.limitStorage(4000) // each video of 1000 bytes reserves 2000
	if p := e.call("POST", "/uploads", submission(newVideo(), newVideo(), newVideo()), 507); p["type"] != "/problems/storage-full" {
		t.Error(p)
	}
	if n := e.scalar(`SELECT count(*) FROM submissions`); n != 0 {
		t.Errorf("%d submissions created", n)
	}
	first := e.submit()
	e.submit()
	e.call("POST", "/uploads", submission(newVideo()), 507)

	// The real size replaces the estimate: 1000 + 2 × 100.
	e.media.size = 100
	e.storage.put("originals/"+first.id, 1000)
	e.complete(first, 202)
	e.work(domain.JobProcess)
	if n := e.scalar(usedBytes); n != 3200 {
		t.Errorf("%d bytes counted", n)
	}
	e.call("POST", "/uploads", submission(newVideo()), 507)

	// Deleting files frees their space.
	e.exec(`UPDATE videos SET upload_expires_at = now() WHERE status = 'pending_upload'`)
	if err := e.maintenance.ExpireUploads(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.call("POST", "/uploads", submission(newVideo()), 507)
	e.work(domain.JobDeleteFiles)
	e.submit()
}

func TestStorageFullWhileProcessing(t *testing.T) {
	e := setup(t)
	e.limitStorage(2500)
	u := e.submit()
	e.storage.put("originals/"+u.id, 1000)
	e.complete(u, 202)
	e.media.size = 1000 // 3000 in total
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "processing_failed")
	if n := e.storage.count(); n != 1 {
		t.Errorf("%d files stored", n)
	}
	e.limitStorage(3000)
	e.login()
	e.call("POST", "/moderation/videos/"+u.id+"/retry", nil, 202)
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "pending_review")
}

func TestStorageLimitWithConcurrentUploads(t *testing.T) {
	e := setup(t)
	e.limitStorage(6000)
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			res := e.send("POST", "/uploads", submission(newVideo()))
			mu.Lock()
			codes[res.StatusCode]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[201] != 3 || codes[507] != 7 {
		t.Errorf("answers: %v", codes)
	}
}
