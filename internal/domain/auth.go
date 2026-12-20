package domain

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	SessionPrefix = "bps1."

	pbkdf2Rounds = 600_000
	sessionTTL   = 12 * time.Hour
	sessionMax   = 30 * 24 * time.Hour
)

var errSession = errors.New("login expired or ended: sign in again")

type Auth struct {
	Username string
	Hash     string
}

type sessionClaims struct {
	Sub      string    `json:"sub"`
	AuthTime time.Time `json:"auth_time"`
	Exp      time.Time `json:"exp"`
}

func HashPassword(password string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key, _ := pbkdf2.Key(sha256.New, password, salt, pbkdf2Rounds, 32)
	enc := base64.RawStdEncoding.EncodeToString
	return "pbkdf2-sha256$" + strconv.Itoa(pbkdf2Rounds) + "$" + enc(salt) + "$" + enc(key)
}

func VerifyPassword(hash, password string) bool {
	f := strings.Split(hash, "$")
	if len(f) != 4 || f[0] != "pbkdf2-sha256" {
		return false
	}
	rounds, err := strconv.Atoi(f[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(f[2])
	want, err3 := base64.RawStdEncoding.DecodeString(f[3])
	if err != nil || err2 != nil || err3 != nil || rounds < 1 {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(key, want) == 1
}

func (a Auth) Session(now time.Time) (token string, exp time.Time) {
	return a.issue(now, now)
}

func (a Auth) Refresh(token string, now time.Time) (string, time.Time, error) {
	c, err := a.open(token)
	if err != nil {
		return "", time.Time{}, errSession
	}
	if c.AuthTime.IsZero() || !now.Before(c.AuthTime.Add(sessionMax)) {
		return "", time.Time{}, errors.New("login is 30 days old: sign in again")
	}
	fresh, exp := a.issue(c.AuthTime, now)
	return fresh, exp, nil
}

func (a Auth) SessionExpiry(token string) (time.Time, bool) {
	c, err := a.open(token)
	if err != nil || !time.Now().Before(c.Exp) {
		return time.Time{}, false
	}
	return c.Exp, true
}

func (a Auth) issue(login, now time.Time) (string, time.Time) {
	exp := now.Add(sessionTTL)
	if limit := login.Add(sessionMax); exp.After(limit) {
		exp = limit
	}
	plain, _ := json.Marshal(sessionClaims{Sub: a.Username, AuthTime: login.UTC(), Exp: exp.UTC()})
	gcm := a.gcm()
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	sealed := gcm.Seal(nonce, nonce, plain, []byte(SessionPrefix))
	return SessionPrefix + base64.RawURLEncoding.EncodeToString(sealed), exp
}

func (a Auth) open(token string) (sessionClaims, error) {
	var c sessionClaims
	if a.Hash == "" {
		return c, errSession
	}
	enc, ok := strings.CutPrefix(token, SessionPrefix)
	if !ok {
		return c, errSession
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return c, errSession
	}
	gcm := a.gcm()
	ns := gcm.NonceSize()
	if len(raw) < ns+gcm.Overhead() {
		return c, errSession
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], []byte(SessionPrefix))
	if err != nil {
		return c, errSession
	}
	if err := json.Unmarshal(plain, &c); err != nil || c.Sub != a.Username {
		return sessionClaims{}, errSession
	}
	return c, nil
}

func (a Auth) gcm() cipher.AEAD {
	k, _ := hkdf.Key(sha256.New, []byte(a.Hash), []byte(a.Username), "bundle-pilot session v1", 32)
	block, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(block)
	return gcm
}
