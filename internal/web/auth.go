package web

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cookieName    = "hpb_live_session"
	sessionMaxAge = 7 * 24 * time.Hour
)

type auth struct {
	disabled bool
	user     string
	pass     string
	key      []byte

	mu       sync.Mutex
	failures int
	lastFail time.Time
}

func (a *auth) checkCredentials(user, pass string) bool {
	uh := sha256.Sum256([]byte(user))
	ph := sha256.Sum256([]byte(pass))
	wu := sha256.Sum256([]byte(a.user))
	wp := sha256.Sum256([]byte(a.pass))
	okU := subtle.ConstantTimeCompare(uh[:], wu[:]) == 1
	okP := subtle.ConstantTimeCompare(ph[:], wp[:]) == 1
	return okU && okP
}

// throttle slows down repeated failed logins (all clients share one counter
// because they usually arrive through the same reverse proxy).
func (a *auth) throttle() {
	a.mu.Lock()
	if time.Since(a.lastFail) > 10*time.Minute {
		a.failures = 0
	}
	n := a.failures
	a.mu.Unlock()
	if n > 3 {
		d := time.Duration(n-3) * time.Second
		if d > 10*time.Second {
			d = 10 * time.Second
		}
		time.Sleep(d)
	}
}

func (a *auth) recordFailure() {
	a.mu.Lock()
	a.failures++
	a.lastFail = time.Now()
	a.mu.Unlock()
}

func (a *auth) recordSuccess() {
	a.mu.Lock()
	a.failures = 0
	a.mu.Unlock()
}

func (a *auth) sign(payload string) string {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte(payload))
	return hex.EncodeToString(m.Sum(nil))
}

func (a *auth) newCookie(r *http.Request) *http.Cookie {
	nonce := make([]byte, 12)
	_, _ = rand.Read(nonce)
	exp := time.Now().Add(sessionMaxAge).Unix()
	payload := strconv.FormatInt(exp, 10) + "." + base64.RawURLEncoding.EncodeToString(nonce)
	return &http.Cookie{
		Name:     cookieName,
		Value:    payload + "." + a.sign(payload),
		Path:     "/",
		MaxAge:   int(sessionMaxAge.Seconds()),
		HttpOnly: true,
		Secure:   isHTTPS(r),
		SameSite: http.SameSiteStrictMode,
	}
}

func (a *auth) validCookie(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(c.Value, '.')
	if i < 0 {
		return false
	}
	payload, sig := c.Value[:i], c.Value[i+1:]
	if !hmac.Equal([]byte(sig), []byte(a.sign(payload))) {
		return false
	}
	expStr, _, ok := strings.Cut(payload, ".")
	if !ok {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	return err == nil && time.Now().Unix() < exp
}

func (a *auth) validBasic(r *http.Request) bool {
	u, p, ok := r.BasicAuth()
	return ok && a.checkCredentials(u, p)
}

// authorized accepts a session cookie or HTTP basic auth (for scripts).
func (a *auth) authorized(r *http.Request) bool {
	return a.disabled || a.validCookie(r) || a.validBasic(r)
}

func isHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
