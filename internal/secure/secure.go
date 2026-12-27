// Package secure holds the cryptography: password hashing, keyed hashes and
// encryption at rest.
package secure

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/argon2"
)

// Argon2id hashes passwords with the parameters OWASP recommends.
type Argon2id struct{}

const (
	argonMemory  = 19 * 1024 // KiB
	argonTime    = 2
	argonThreads = 1
	saltLength   = 16
	keyLength    = 32
)

func (Argon2id) Hash(password string) (string, error) {
	salt := make([]byte, saltLength)
	rand.Read(salt) // never fails
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, keyLength)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// Verify uses the parameters stored in the hash, so they can be raised later
// without invalidating existing passwords.
func (Argon2id) Verify(password, hash string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var version int
	var memory, time uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &time, &threads); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, time, memory, threads, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Keys derives independent keys from the application secret.
type Keys struct {
	hash []byte
	aead cipher.AEAD
}

func NewKeys(secret []byte) (*Keys, error) {
	if len(secret) < 32 {
		return nil, errors.New("the secret must be at least 32 bytes")
	}
	hash, err := hkdf.Key(sha256.New, secret, nil, "boardarchives keyed hash", 32)
	if err != nil {
		return nil, err
	}
	enc, err := hkdf.Key(sha256.New, secret, nil, "boardarchives encryption", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(enc)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Keys{hash, aead}, nil
}

func (k *Keys) Hash(value string) []byte {
	m := hmac.New(sha256.New, k.hash)
	m.Write([]byte(value))
	return m.Sum(nil)
}

func (k *Keys) Encrypt(plain string) ([]byte, error) {
	return k.aead.Seal(nil, nil, []byte(plain), nil), nil
}

func (k *Keys) Decrypt(sealed []byte) (string, error) {
	b, err := k.aead.Open(nil, nil, sealed, nil)
	if err != nil {
		return "", errors.New("cannot decrypt: was APP_SECRET changed?")
	}
	return string(b), nil
}
