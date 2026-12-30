package integration

import (
	"errors"
	"strings"
	"testing"
	"time"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"
)

func (e *env) approved() string {
	e.t.Helper()
	u := e.pendingReview()
	e.login()
	e.call("POST", "/moderation/videos/"+u.id+"/approve", object{"caption": "Nice"}, 202)
	return u.id
}

func (e *env) publishedOnce(id string) {
	e.t.Helper()
	e.wantStatus(id, "published")
	if n := len(e.instagram.posts); n != 1 {
		e.t.Fatalf("%d posts on Instagram", n)
	}
}

func TestProcessingRetriesThenFails(t *testing.T) {
	e := setup(t)
	u := e.submit()
	e.storage.put("originals/"+u.id, 1000)
	e.complete(u, 202)
	e.media.err = errors.New("ffmpeg crashed")
	e.work(domain.JobProcess)
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "processing")
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "processing_failed")
	if s := e.call("GET", "/uploads/"+u.id, nil, 200, "X-Upload-Token", u.token); s["status"] != "failed" {
		t.Error(s)
	}
	e.login()
	path := "/moderation/videos/" + u.id
	if v := e.call("GET", path, nil, 200); v["last_error"] != "ffmpeg crashed" {
		t.Error(v)
	}
	// A permanent error is not retried.
	e.call("POST", path+"/retry", nil, 202)
	e.media.err = domain.Permanent("not a video")
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "processing_failed")

	e.call("POST", path+"/retry", nil, 202)
	e.media.err = nil
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "pending_review")

	e.exec(`UPDATE videos SET status = 'processing_failed', files_deleted_at = now()`)
	if p := e.call("POST", path+"/retry", nil, 409); p["type"] != "/problems/files-deleted" {
		t.Error(p)
	}
}

func TestDeadWorkerIsReplaced(t *testing.T) {
	e := setup(t)
	u := e.submit()
	e.storage.put("originals/"+u.id, 1000)
	e.complete(u, 202)
	jobs := e.worker.Jobs
	dead, err := jobs.Claim(e.ctx, domain.JobProcess, time.Minute)
	if err != nil || dead == nil {
		t.Fatal(err)
	}
	if other, _ := jobs.Claim(e.ctx, domain.JobProcess, time.Minute); other != nil {
		t.Fatal("the same job was given twice")
	}
	e.exec(`UPDATE jobs SET locked_until = now() - interval '1 second'`)
	e.work(domain.JobProcess)
	e.wantStatus(u.id, "pending_review")
	if err := jobs.Fail(e.ctx, *dead, "late"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("the dead worker changed the job: %v", err)
	}
}

func TestPublishAnswerLost(t *testing.T) {
	e := setup(t)
	id := e.approved()
	e.work(domain.JobPublish)
	e.instagram.status, e.instagram.loseAnswer = usecase.ContainerFinished, true
	e.work(domain.JobPublish)
	e.wantStatus(id, "publishing")
	e.work(domain.JobPublish) // finds the post instead of publishing again
	e.publishedOnce(id)
}

func TestPublishLinkLost(t *testing.T) {
	e := setup(t)
	id := e.approved()
	e.work(domain.JobPublish)
	e.instagram.status, e.instagram.failMedia = usecase.ContainerFinished, true
	for range 5 {
		e.work(domain.JobPublish)
	}
	e.wantStatus(id, "publishing_failed")
	e.instagram.failMedia = false
	e.call("POST", "/moderation/videos/"+id+"/retry", nil, 202)
	e.work(domain.JobPublish)
	e.publishedOnce(id)
}

func TestPublishContainerExpired(t *testing.T) {
	e := setup(t)
	id := e.approved()
	e.work(domain.JobPublish)
	e.instagram.status = usecase.ContainerExpired
	e.work(domain.JobPublish)
	e.work(domain.JobPublish)
	e.instagram.status = usecase.ContainerFinished
	e.work(domain.JobPublish)
	e.publishedOnce(id)
	if e.instagram.containers != 2 {
		t.Errorf("%d containers", e.instagram.containers)
	}
}

func TestPublishWaitsForQuota(t *testing.T) {
	e := setup(t)
	id := e.approved()
	e.instagram.used = 50
	for range 8 { // more than the allowed attempts
		e.work(domain.JobPublish)
	}
	e.wantStatus(id, "approved")
	if e.instagram.containers != 0 {
		t.Error("a container was created over the limit")
	}
	e.instagram.used = 49
	e.work(domain.JobPublish)
	e.instagram.status = usecase.ContainerFinished
	e.work(domain.JobPublish)
	e.publishedOnce(id)
}

func TestOnePublicationAtATime(t *testing.T) {
	e := setup(t)
	e.approved()
	u := e.pendingReview()
	e.call("POST", "/moderation/videos/"+u.id+"/approve", object{"caption": ""}, 202)
	first, err := e.worker.Jobs.Claim(e.ctx, domain.JobPublish, time.Minute)
	if err != nil || first == nil {
		t.Fatal(err)
	}
	if second, err := e.worker.Jobs.Claim(e.ctx, domain.JobPublish, time.Minute); second != nil || err != nil {
		t.Errorf("two publications at once: %v %v", second, err)
	}
}

func TestExpiry(t *testing.T) {
	e := setup(t)
	u := e.submit()
	e.storage.put("originals/"+u.id, 1000)
	e.exec(`UPDATE videos SET upload_expires_at = now() - interval '1 second'`)
	if p := e.complete(u, 409); p["type"] != "/problems/upload-expired" {
		t.Error(p)
	}
	if err := e.maintenance.ExpireUploads(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.wantStatus(u.id, "expired")
	e.work(domain.JobDeleteFiles)
	if e.storage.count() != 0 {
		t.Error("the file was not deleted")
	}
	e.complete(u, 409)
}

func TestRejectDeletesFiles(t *testing.T) {
	e := setup(t)
	kept, rejected := e.pendingReview(), e.pendingReview()
	e.login()
	path := "/moderation/videos/" + rejected.id
	e.call("POST", path+"/reject", object{"reason": "spam", "note": "x"}, 200)
	e.work(domain.JobDeleteFiles)
	for key := range e.storage.files {
		if !strings.Contains(key, kept.id) {
			t.Errorf("%s was not deleted", key)
		}
	}
	if n := e.storage.count(); n != 3 { // original, processed and preview of the other one
		t.Errorf("%d files", n)
	}
	if v := e.call("GET", path, nil, 200); v["status"] != "rejected" || v["preview_url"] != nil {
		t.Error(v)
	}
	// The purge catches a rejected video whose files are still there.
	e.exec(`UPDATE videos SET files_deleted_at = NULL WHERE id = $1`, rejected.id)
	if err := e.maintenance.Purge(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.work(domain.JobDeleteFiles)
}

func TestRetention(t *testing.T) {
	e := setup(t)
	e.pendingReview() // recent, so its files are kept
	purged := e.pendingReview()
	e.exec(`UPDATE videos SET status = 'publishing_failed'`)
	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/p/UNKNOWN1", "reason": "other", "contact_email": "a@b.test", "turnstile_token": "ok"}, 202)
	e.exec(`UPDATE takedown_requests SET status = 'declined', resolved_at = now() - interval '200 days'`)
	e.exec(`UPDATE videos SET updated_at = now() - interval '200 days' WHERE id = $1`, purged.id)
	if err := e.maintenance.Purge(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.work(domain.JobDeleteFiles)
	if n := e.storage.count(); n != 3 { // original, processed and preview of the kept one
		t.Errorf("%d files", n)
	}
	if n := e.scalar(`SELECT count(*) FROM submissions WHERE instagram_username = 'deleted' AND consent_ip_hash IS NULL`); n != 1 {
		t.Errorf("%d submissions anonymized", n)
	}
	if n := e.scalar(`SELECT count(*) FROM takedown_requests WHERE contact_email IS NOT NULL`); n != 0 {
		t.Error("contact email kept")
	}
	if err := e.maintenance.Purge(e.ctx); err != nil || e.scalar(`SELECT count(*) FROM jobs WHERE status = 'queued'`) != 0 {
		t.Errorf("purged twice: %v", err)
	}
}

func TestNotifications(t *testing.T) {
	e := setup(t)
	e.pendingReview()
	e.pendingReview()
	e.login()
	e.mailer.err = errors.New("SMTP is down")
	if err := e.maintenance.Notify(e.ctx); err == nil {
		t.Error("no error")
	}
	e.mailer.err = nil
	for range 2 {
		if err := e.maintenance.Notify(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.mailer.sent) != 1 || e.mailer.sent[0].Subject != "2 video(s) to review" || e.mailer.sent[0].To[0] != "mod@site.test" {
		t.Errorf("sent: %+v", e.mailer.sent)
	}
	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/p/UNKNOWN1", "reason": "other", "turnstile_token": "ok"}, 202)
	if err := e.maintenance.Notify(e.ctx); err != nil || len(e.mailer.sent) != 2 {
		t.Errorf("%d sent, %v", len(e.mailer.sent), err)
	}
}

func TestTokenRefresh(t *testing.T) {
	e := setup(t)
	refresh := func(days int, wantCalls int) {
		t.Helper()
		at := time.Now().AddDate(0, 0, days)
		if err := e.maintenance.Tokens.Save(e.ctx, usecase.InstagramToken{Value: "tok", ExpiresAt: &at}); err != nil {
			t.Fatal(err)
		}
		if err := e.maintenance.RefreshToken(e.ctx); err != nil || e.instagram.refreshCalls != wantCalls {
			t.Errorf("%d calls, %v", e.instagram.refreshCalls, err)
		}
	}
	refresh(50, 0)
	refresh(10, 1)
	if tok, err := e.maintenance.Tokens.Get(e.ctx); err != nil || tok.Value != "tok+" {
		t.Errorf("%q %v", tok.Value, err)
	}
	if n := e.scalar(`SELECT count(*) FROM instagram_token WHERE position('tok'::bytea in ciphertext) > 0`); n != 0 {
		t.Error("the token is readable in the database")
	}
}
