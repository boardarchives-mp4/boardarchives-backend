package integration

import (
	"slices"
	"testing"

	"boardarchives-backend/internal/domain"
	"boardarchives-backend/internal/usecase"
)

// submitMany sends n videos in one submission, and processes the first ready ones.
func (e *env) submitMany(n, ready int) (submissionID, token string, ids []string) {
	e.t.Helper()
	videos := make([]object, n)
	for i := range videos {
		videos[i] = newVideo()
	}
	out := e.call("POST", "/uploads", submission(videos...), 201)
	token = out["upload_token"].(string)
	for i, v := range out["videos"].([]any) {
		id := v.(object)["video_id"].(string)
		ids = append(ids, id)
		if i < ready {
			e.storage.put("originals/"+id, 1000)
			e.complete(upload{id: id, token: token}, 202)
			e.work(domain.JobProcess)
		}
	}
	return out["submission_id"].(string), token, ids
}

func TestCarousel(t *testing.T) {
	e := setup(t)
	sub, token, ids := e.submitMany(4, 3)
	e.login()
	path := "/moderation/submissions/" + sub
	if v := e.call("GET", path, nil, 200)["videos"].([]any); len(v) != 4 || v[0].(object)["preview_url"] == nil || v[3].(object)["preview_url"] != nil {
		t.Fatal(v)
	}
	e.call("GET", "/moderation/submissions/00000000-0000-0000-0000-000000000000", nil, 404)

	body := func(ids ...string) object { return object{"video_ids": ids, "caption": "Nice"} }
	if p := e.call("POST", path+"/approve", body(ids[:3]...), 409); p["type"] != "/problems/submission-not-ready" {
		t.Error(p)
	}
	e.exec(`UPDATE videos SET status = 'expired' WHERE id = $1`, ids[3])
	e.call("POST", "/moderation/videos/"+ids[1]+"/reject", object{"reason": "spam"}, 200)
	e.call("POST", path+"/approve", body(ids[0]), 409)     // ids[2] would be left behind
	e.call("POST", path+"/approve", body(ids[:3]...), 409) // ids[1] is rejected
	withSong := body(ids[0], ids[2])
	withSong["song_id"] = "1"
	e.call("POST", path+"/approve", withSong, 400)
	e.call("POST", path+"/approve", body(ids[2], ids[0]), 202)
	e.call("POST", path+"/approve", body(ids[2], ids[0]), 409)

	e.work(domain.JobPublish) // creates the items
	e.work(domain.JobPublish) // still in progress
	if e.instagram.items != 2 || e.instagram.containers != 0 {
		t.Fatalf("%d items, %d containers", e.instagram.items, e.instagram.containers)
	}
	e.instagram.itemStatus = usecase.ContainerError
	e.work(domain.JobPublish) // forgets them
	e.wantStatus(ids[2], "publishing")
	e.work(domain.JobPublish) // creates new ones
	e.instagram.itemStatus = usecase.ContainerFinished
	e.work(domain.JobPublish)
	if !slices.Equal(e.instagram.carousel, []string{"item3", "item4"}) {
		t.Fatalf("carousel: %v", e.instagram.carousel)
	}
	e.instagram.status, e.instagram.failMedia = usecase.ContainerFinished, true
	for range 4 {
		e.work(domain.JobPublish)
	}
	e.wantStatus(ids[0], "publishing_failed")
	e.wantStatus(ids[2], "publishing_failed")
	e.instagram.failMedia = false
	e.call("POST", "/moderation/videos/"+ids[2]+"/retry", nil, 202) // any video of the post
	e.work(domain.JobPublish)
	e.publishedOnce(ids[0])
	e.publishedOnce(ids[2])
	e.wantStatus(ids[1], "rejected")
	for _, id := range []string{ids[0], ids[2]} {
		if s := e.call("GET", "/uploads/"+id, nil, 200, "X-Upload-Token", token); s["instagram_url"] == nil {
			t.Error(s)
		}
	}

	e.call("POST", "/takedown-requests", object{"instagram_url": "https://instagram.com/p/CODE123", "reason": "copyright", "turnstile_token": "ok"}, 202)
	req := e.call("GET", "/moderation/takedown-requests", nil, 200)["items"].([]any)[0].(object)
	e.call("POST", "/moderation/takedown-requests/"+req["id"].(string)+"/resolve", object{"decision": "removed"}, 200)
	e.wantStatus(ids[0], "removed")
	e.wantStatus(ids[2], "removed")
	for range 3 { // with the rejected one
		e.work(domain.JobDeleteFiles)
	}
	if n := e.storage.count(); n != 0 {
		t.Errorf("%d files left", n)
	}
}

func TestSongs(t *testing.T) {
	e := setup(t)
	if s := e.call("GET", "/songs?q=x", nil, 200)["items"].([]any)[0].(object); s["title"] != "One x" || s["cover_url"] != nil {
		t.Error(s)
	}
	with := func(song any, videos ...object) object { o := submission(videos...); o["song_id"] = song; return o }
	e.call("POST", "/uploads", with("1", newVideo(), newVideo()), 400)
	e.call("POST", "/uploads", with("404", newVideo()), 400)
	e.call("POST", "/uploads", with("../me", newVideo()), 400)

	e.login()
	// What the moderator sends, and the song that is posted.
	for _, tc := range []struct {
		send object
		want string
	}{
		{object{}, "1"}, {object{"song_id": nil}, ""}, {object{"song_id": "2"}, "2"},
	} {
		out := e.call("POST", "/uploads", with("1", newVideo()), 201)
		id := out["videos"].([]any)[0].(object)["video_id"].(string)
		e.exec(`UPDATE videos SET status = 'pending_review' WHERE id = $1`, id)
		if v := e.call("GET", "/moderation/videos/"+id, nil, 200); v["song"].(object)["title"] != "Song 1" {
			t.Error(v)
		}
		tc.send["video_ids"], tc.send["caption"] = []string{id}, ""
		e.call("POST", "/moderation/submissions/"+out["submission_id"].(string)+"/approve", tc.send, 202)
		e.work(domain.JobPublish)
		got := ""
		if e.instagram.song != nil {
			got = e.instagram.song.ID
		}
		if got != tc.want {
			t.Errorf("song %q, want %q", got, tc.want)
		}
		e.exec(`UPDATE jobs SET status = 'done'`)
	}

	e.songs.Catalog, e.uploads.Songs = nil, nil
	if p := e.call("GET", "/songs", nil, 503); p["type"] != "/problems/songs-unavailable" {
		t.Error(p)
	}
	e.call("POST", "/uploads", with("1", newVideo()), 400)
	e.call("POST", "/uploads", with(nil, newVideo()), 201)
}
