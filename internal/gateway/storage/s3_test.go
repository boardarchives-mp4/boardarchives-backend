package storage

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPresignPutSignsTypeAndSize(t *testing.T) {
	s := New(Config{Endpoint: "https://acc.r2.cloudflarestorage.com", Region: "auto", Bucket: "b", AccessKeyID: "id", SecretAccessKey: "secret"})
	sign := func(size int64) url.Values {
		p, err := s.PresignPut(context.Background(), "originals/x", "video/mp4", size, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(p.URL)
		if u.Path != "/b/originals/x" || p.Headers["Content-Type"] != "video/mp4" {
			t.Errorf("unexpected target %s %v", u.Path, p.Headers)
		}
		return u.Query()
	}
	q := sign(123)
	if got := q.Get("X-Amz-SignedHeaders"); got != "content-length;content-type;host" {
		t.Errorf("signed headers: %s", got)
	}
	if q.Get("X-Amz-Expires") != "3600" {
		t.Errorf("expires: %s", q.Get("X-Amz-Expires"))
	}
	for k := range q {
		if strings.Contains(strings.ToLower(k), "checksum") {
			t.Errorf("browsers do not send %s", k)
		}
	}
	if q.Get("X-Amz-Signature") == sign(124).Get("X-Amz-Signature") {
		t.Error("the size is not part of the signature")
	}
}
