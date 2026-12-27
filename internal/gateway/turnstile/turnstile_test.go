package turnstile

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"boardarchives-backend/internal/domain"
)

func TestVerify(t *testing.T) {
	for name, tc := range map[string]struct {
		answer          string
		ok, isVisitorOf bool
	}{
		"valid":          {`{"success":true,"hostname":"example.com"}`, true, false},
		"other site":     {`{"success":true,"hostname":"evil.com"}`, false, true},
		"used token":     {`{"success":false,"error-codes":["timeout-or-duplicate"]}`, false, true},
		"our bad secret": {`{"success":false,"error-codes":["invalid-input-secret"]}`, false, false},
		"outage":         {`<html>`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.FormValue("secret") != "s" || r.FormValue("response") != "tok" || r.FormValue("remoteip") != "1.2.3.4" {
					t.Errorf("unexpected form %v", r.Form)
				}
				io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			v := New("s", []string{"example.com"})
			v.URL = srv.URL
			err := v.Verify(context.Background(), "tok", "1.2.3.4")
			if (err == nil) != tc.ok || errors.Is(err, domain.ErrCaptchaFailed) != tc.isVisitorOf {
				t.Errorf("got %v", err)
			}
		})
	}
}
