package config

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	valid := map[string]string{
		"DATABASE_URL": "postgres://x", "SITE_URL": "https://site.test/", "APP_SECRET": strings.Repeat("A", 43) + "=",
		"TURNSTILE_SECRET_KEY": "real", "S3_ENDPOINT": "https://r2", "S3_BUCKET": "b", "S3_ACCESS_KEY_ID": "i", "S3_SECRET_ACCESS_KEY": "s",
	}
	set := func(t *testing.T, over map[string]string) {
		for k, v := range valid {
			t.Setenv(k, v)
		}
		for k, v := range over {
			t.Setenv(k, v)
		}
	}
	t.Run("defaults", func(t *testing.T) {
		set(t, nil)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !c.Production || !c.SecureCookie || c.AllowedOrigins[0] != "https://site.test" || c.TurnstileHostnames[0] != "site.test" {
			t.Errorf("%+v", c)
		}
	})
	for key, value := range map[string]string{
		"SITE_URL": "site.test", "APP_SECRET": "c2hvcnQ=", "TURNSTILE_SECRET_KEY": "1x0000000000000000000000000000000AA",
		"UPLOAD_DEADLINE": "1m", "TRUSTED_PROXIES": "caddy", "APP_ENV": "prod", "INSTAGRAM_LOGIN": "x", "S3_BUCKET": "", "SESSION_TTL": "12",
	} {
		t.Run(key, func(t *testing.T) {
			set(t, map[string]string{key: value})
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), key) {
				t.Errorf("got %v", err)
			}
		})
	}
}
