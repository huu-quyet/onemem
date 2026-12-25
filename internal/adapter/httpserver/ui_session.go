package httpserver

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	uiSessionAge  = 12 * time.Hour
	maxUISessions = 1000
)

// uiSession is what a browser that signed in may do: exactly what its token may.
type uiSession struct {
	token   string
	user    string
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

// add returns "" when too many sessions are open.
func (u *uiSessions) add(token, user string) string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // never fails since Go 1.24
	key := base64.RawURLEncoding.EncodeToString(raw)
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	for k, s := range u.byKey {
		if !now.Before(s.expires) {
			delete(u.byKey, k)
		}
	}
	if len(u.byKey) >= maxUISessions {
		return ""
	}
	u.byKey[key] = uiSession{token: token, user: user, expires: now.Add(uiSessionAge)}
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
