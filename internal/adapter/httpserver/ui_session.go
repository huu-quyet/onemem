package httpserver

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	uiSessionAge = 12 * time.Hour
	// The oldest session makes room, first among those of the same user, so nobody can
	// keep the others out.
	maxUserUISessions = 10
	maxUISessions     = 10_000
)

// uiSession is what a browser that signed in may do: exactly what its token may.
type uiSession struct {
	token   string
	user    string
	owner   string // the tenant and user it reads as
	expires time.Time
}

// uiSessions keeps the tokens out of the browser, which gets a random name instead.
// They live in memory: a restart signs everybody out.
type uiSessions struct {
	mu    sync.Mutex
	now   func() time.Time
	byKey map[string]uiSession
}

func newUISessions(now func() time.Time) *uiSessions {
	return &uiSessions{now: now, byKey: map[string]uiSession{}}
}

func (u *uiSessions) add(session uiSession) string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails since Go 1.24
	key := base64.RawURLEncoding.EncodeToString(raw)
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	own, oldest, oldestOwn := 0, "", ""
	older := func(k, than string) bool { return than == "" || u.byKey[k].expires.Before(u.byKey[than].expires) }
	for k, s := range u.byKey {
		if !now.Before(s.expires) {
			delete(u.byKey, k)
			continue
		}
		if older(k, oldest) {
			oldest = k
		}
		if s.owner == session.owner {
			own++
			if older(k, oldestOwn) {
				oldestOwn = k
			}
		}
	}
	if own >= maxUserUISessions {
		delete(u.byKey, oldestOwn)
	} else if len(u.byKey) >= maxUISessions {
		delete(u.byKey, oldest)
	}
	session.expires = now.Add(uiSessionAge)
	u.byKey[key] = session
	return key
}

func (u *uiSessions) get(key string) (uiSession, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	s, ok := u.byKey[key]
	return s, ok && u.now().Before(s.expires)
}

func (u *uiSessions) remove(key string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.byKey, key)
}
