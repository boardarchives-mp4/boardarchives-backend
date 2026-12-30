package integration

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"boardarchives-backend/internal/domain"
)

func TestFromUploadToRemoval(t *testing.T) {
	e := setup(t)
	if n := len(e.call("GET", "/boards", nil, 200)["items"].([]any)); n != 4 {
		t.Errorf("%d boards", n)
	}
	u := e.submit()
	path := "/uploads/" + u.id
	if p := e.complete(u, 409); p["type"] != "/problems/file-missing" {
		t.Error(p)
	}
	e.storage.put("originals/"+u.id, 999)
	if p := e.complete(u, 409); p["type"] != "/problems/file-size-mismatch" {
		t.Error(p)
	}
	e.storage.put("originals/"+u.id, 1000)
	e.complete(u, 202)
	if s := e.complete(u, 202); s["status"] != "processing" || e.scalar(`SELECT count(*) FROM jobs`) != 1 {
		t.Error("completing twice is not idempotent")
	}
	e.call("GET", path, nil, 401)
	e.call("GET", path, nil, 401, "X-Upload-Token", "wrong")
	e.call("GET", "/uploads/00000000-0000-0000-0000-000000000000", nil, 404, "X-Upload-Token", u.token)
	e.call("GET", "/uploads/nonsense", nil, 404, "X-Upload-Token", u.token)

	e.work(domain.JobProcess)
	if s := e.call("GET", path, nil, 200, "X-Upload-Token", u.token); s["status"] != "in_review" {
		t.Error(s)
	}

	e.login()
	if items := e.call("GET", "/moderation/videos", nil, 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("%d videos to review", len(items))
	}
	mod := "/moderation/videos/" + u.id
	if v := e.call("GET", mod, nil, 200); v["duration_seconds"] != 12.5 || v["height"] != 1280.0 || !strings.Contains(v["preview_url"].(string), "previews/") {
		t.Error(v)
	}
	approve := "/moderation/submissions/" + u.submission + "/approve"
	e.call("POST", approve, object{"video_ids": []string{u.id}}, 400)
	e.call("POST", approve, object{"caption": "Nice"}, 400)
	e.call("POST", approve, object{"video_ids": []string{u.id}, "caption": strings.Repeat("#a ", 31)}, 400)
	if v := e.approve(u, "Nice")["videos"].([]any)[0].(object); v["status"] != "approved" {
		t.Error(v)
	}
	e.call("POST", mod+"/reject", object{"reason": "spam"}, 409)
	e.call("POST", mod+"/retry", nil, 409)

	e.work(domain.JobPublish) // creates the container
	e.wantStatus(u.id, "publishing")
	e.work(domain.JobPublish) // still in progress
	e.instagram.status = "FINISHED"
	e.work(domain.JobPublish)
	s := e.call("GET", path, nil, 200, "X-Upload-Token", u.token)
	if s["status"] != "published" || s["instagram_url"] != "https://www.instagram.com/reel/CODE123/" {
		t.Error(s)
	}

	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/x.y/p/CODE123?igsh=1", "reason": "copyright",
		"contact_email": "a@b.test", "turnstile_token": "ok"}, 202)
	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/p/UNKNOWN1", "reason": "other", "turnstile_token": "ok"}, 202)
	e.call("POST", "/takedown-requests", object{"instagram_url": "https://evil.test/p/CODE123", "reason": "other", "turnstile_token": "ok"}, 400)
	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/p/CODE123", "reason": "other", "turnstile_token": "bad"}, 403)
	items := e.call("GET", "/moderation/takedown-requests", nil, 200)["items"].([]any)
	if len(items) != 2 || items[0].(object)["video_id"] != u.id || items[1].(object)["video_id"] != nil {
		t.Fatal(items)
	}
	resolve := "/moderation/takedown-requests/" + items[0].(object)["id"].(string) + "/resolve"
	e.call("POST", resolve, object{"decision": "maybe"}, 400)
	if r := e.call("POST", resolve, object{"decision": "removed"}, 200); r["status"] != "removed" || r["resolved_at"] == nil {
		t.Error(r)
	}
	e.call("POST", resolve, object{"decision": "declined"}, 409)
	e.wantStatus(u.id, "removed")
	e.work(domain.JobDeleteFiles)
	if n := e.storage.count(); n != 0 {
		t.Errorf("%d files left", n)
	}
	if v := e.call("GET", mod, nil, 200); v["preview_url"] != nil {
		t.Error("preview of a deleted file")
	}
}

func TestOptionalUsernameAndGrade(t *testing.T) {
	e := setup(t)
	omitted, null, blank := submission(newVideo()), submission(newVideo()), submission(newVideo())
	delete(omitted, "instagram_username")
	delete(omitted["videos"].([]object)[0], "grade")
	null["instagram_username"], null["videos"].([]object)[0]["grade"] = nil, nil
	blank["instagram_username"], blank["videos"].([]object)[0]["grade"] = "", ""
	for _, body := range []object{omitted, null, blank} {
		e.call("POST", "/uploads", body, 201)
	}
	invalid := submission(newVideo())
	invalid["instagram_username"] = "@alex"
	e.call("POST", "/uploads", invalid, 400)

	e.exec(`UPDATE videos SET status = 'pending_review'`)
	e.login()
	items := e.call("GET", "/moderation/videos", nil, 200)["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("%d videos", len(items))
	}
	for _, v := range items {
		if v := v.(object); v["instagram_username"] != nil || v["grade"] != nil {
			t.Error(v)
		}
	}
	if err := e.maintenance.Notify(e.ctx); err != nil {
		t.Fatal(err)
	}
	if body := e.mailer.sent[0].Body; !strings.HasPrefix(body, "- Burden (Kilterboard)\n") {
		t.Error(body)
	}
}

func TestUploadValidation(t *testing.T) {
	e := setup(t)
	with := func(k string, v any) object { o := newVideo(); o[k] = v; return o }
	for name, tc := range map[string]struct {
		body  any
		code  int
		field string
	}{
		"angle out of range": {submission(with("angle", 71)), 400, "videos[0].angle"},
		"angle missing":      {submission(with("angle", nil)), 400, "videos[0].angle"},
		"angle not allowed":  {submission(with("board_id", "outdoor")), 400, "videos[0].angle"},
		"unknown board":      {submission(newVideo(), with("board_id", "x")), 400, "videos[1].board_id"},
		"unknown grade":      {submission(with("grade", "9A")), 400, "videos[0].grade"},
		"type":               {submission(with("content_type", "video/webm")), 400, "videos[0].content_type"},
		"blank name":         {submission(with("boulder_name", "  ")), 400, "videos[0].boulder_name"},
		"no video":           {submission(), 400, "videos"},
		"wrong JSON type":    {submission(with("size_bytes", "big")), 400, "videos[0].size_bytes"},
		"not JSON":           {"{", 400, "body"},
		"too large":          {submission(with("size_bytes", 300_000_001)), 413, ""},
	} {
		p := e.call("POST", "/uploads", tc.body, tc.code)
		if tc.field != "" && p["errors"].([]any)[0].(object)["field"] != tc.field {
			t.Errorf("%s: %v", name, p)
		}
	}
	noConsent := submission(newVideo())
	noConsent["consent"] = false
	e.call("POST", "/uploads", noConsent, 400)
	badCaptcha := submission(newVideo())
	badCaptcha["turnstile_token"] = "bad"
	e.call("POST", "/uploads", badCaptcha, 403)
	if n := e.scalar(`SELECT count(*) FROM videos`); n != 0 {
		t.Errorf("%d videos created", n)
	}
	// Invalid requests did not count; the refused captcha did.
	for range 9 {
		e.submit()
	}
	_, res := e.callFull("POST", "/uploads", submission(newVideo()), 429)
	if res.Header.Get("Retry-After") == "" {
		t.Error("no Retry-After")
	}
	if n := e.scalar(`SELECT count(*) FROM submissions WHERE consent_ip_hash IS NOT NULL AND consent_at IS NOT NULL`); n != 9 {
		t.Errorf("%d consent records", n)
	}
}

func TestSessions(t *testing.T) {
	e := setup(t)
	e.call("GET", "/auth/me", nil, 401)
	e.call("GET", "/moderation/videos", nil, 401)
	e.login()
	c := e.cookie
	if c.Name != "session" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie: %v", c)
	}
	if m := e.call("GET", "/auth/me", nil, 200); m["email"] != "mod@site.test" {
		t.Error(m)
	}
	e.call("POST", "/auth/logout", nil, 403, "Origin", "https://evil.test")
	e.call("POST", "/auth/logout", nil, 403, "Origin", "")
	e.call("POST", "/auth/logout", nil, 204)
	e.call("GET", "/auth/me", nil, 401) // the old cookie is dead

	again := func() {
		t.Helper()
		_, res := e.callFull("POST", "/auth/login", object{"email": "mod@site.test", "password": password}, 200)
		e.cookie = res.Cookies()[0]
	}
	again()
	if err := e.auth.SetDisabled(e.ctx, "mod@site.test", true); err != nil {
		t.Fatal(err)
	}
	e.call("GET", "/auth/me", nil, 401)
	e.call("POST", "/auth/login", object{"email": "mod@site.test", "password": password}, 401)
	if err := e.auth.SetDisabled(e.ctx, "mod@site.test", false); err != nil {
		t.Fatal(err)
	}
	again()
	if err := e.auth.ResetPassword(e.ctx, "mod@site.test", "another long password"); err != nil {
		t.Fatal(err)
	}
	e.call("GET", "/auth/me", nil, 401)
	if _, err := e.auth.CreateModerator(e.ctx, "MOD@site.test", "x", password); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Error(err)
	}
	e.exec(`DELETE FROM rate_limits`)
	for i := range 10 {
		e.call("POST", "/auth/login", object{"email": "nobody@site.test", "password": "wrong"}, 401, "X-Forwarded-For", string(rune('1'+i)))
	}
	e.call("POST", "/auth/login", object{"email": "nobody@site.test", "password": "wrong"}, 429)
}

func TestTwoModeratorsAtOnce(t *testing.T) {
	e := setup(t)
	u := e.pendingReview()
	e.login()
	var mu sync.Mutex
	codes := map[int]int{}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			path, body := "/moderation/submissions/"+u.submission+"/approve", object{"video_ids": []string{u.id}, "caption": ""}
			if i%2 == 0 {
				path, body = "/moderation/videos/"+u.id+"/reject", object{"reason": "spam"}
			}
			res := e.send("POST", path, body)
			mu.Lock()
			codes[res.StatusCode/100*100+res.StatusCode%100]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if codes[200]+codes[202] != 1 || codes[409] != 9 {
		t.Errorf("answers: %v", codes)
	}
}

func TestPages(t *testing.T) {
	e := setup(t)
	out := e.call("POST", "/uploads", submission(newVideo(), newVideo(), newVideo(), newVideo(), newVideo()), 201)
	e.login()
	var seen []string
	cursor := ""
	for {
		p := e.call("GET", "/moderation/videos?status=pending_upload&limit=2"+cursor, nil, 200)
		for _, v := range p["items"].([]any) {
			seen = append(seen, v.(object)["id"].(string))
		}
		if p["next_cursor"] == nil {
			break
		}
		cursor = "&cursor=" + p["next_cursor"].(string)
	}
	for i, v := range out["videos"].([]any) {
		if len(seen) != 5 || seen[i] != v.(object)["video_id"] {
			t.Fatalf("wrong order: %v", seen)
		}
	}
	e.call("GET", "/moderation/videos?limit=101", nil, 400)
	e.call("GET", "/moderation/videos?status=nope", nil, 400)
	e.call("GET", "/moderation/videos?cursor=nope", nil, 400)
}

func TestCORS(t *testing.T) {
	e := setup(t)
	pre := []string{"Access-Control-Request-Method", "POST"}
	if res := e.send("OPTIONS", "/uploads", nil, pre...); res.StatusCode != 204 || res.Header.Get("Access-Control-Allow-Origin") != origin {
		t.Error(res.StatusCode, res.Header)
	}
	if res := e.send("OPTIONS", "/uploads", nil, append(pre, "Origin", "https://evil.test")...); res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("another origin is allowed")
	}
}
