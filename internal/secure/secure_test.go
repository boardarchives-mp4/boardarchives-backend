package secure

import (
	"bytes"
	"testing"
)

func TestPassword(t *testing.T) {
	h, err := Argon2id{}.Hash("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !(Argon2id{}).Verify("correct horse battery", h) {
		t.Error("right password refused")
	}
	for _, bad := range []string{h[:len(h)-4], "", "$argon2id$v=19$m=1,t=1,p=1$$", "plain"} {
		if (Argon2id{}).Verify("correct horse battery", bad) {
			t.Errorf("accepted hash %q", bad)
		}
	}
	if (Argon2id{}).Verify("wrong", h) {
		t.Error("wrong password accepted")
	}
}

func TestKeys(t *testing.T) {
	a, _ := NewKeys(bytes.Repeat([]byte{1}, 32))
	b, _ := NewKeys(bytes.Repeat([]byte{2}, 32))
	sealed, _ := a.Encrypt("token")
	if got, err := a.Decrypt(sealed); got != "token" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := b.Decrypt(sealed); err == nil {
		t.Error("decrypted with another key")
	}
	if bytes.Equal(a.Hash("x"), b.Hash("x")) {
		t.Error("hash does not depend on the key")
	}
	if _, err := NewKeys([]byte("short")); err == nil {
		t.Error("short secret accepted")
	}
}
