package manage

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"sync"
	"time"
)

const (
	DefaultTicketTTL       = 60 * time.Second
	DefaultSessionIdle     = 30 * time.Minute
	DefaultSessionLifetime = 8 * time.Hour
	defaultReplayWindow    = 120 * time.Second
	signingClockSkew       = 60 * time.Second
)

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func digestToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

type ticketRecord struct {
	digest      string
	instanceID  string
	spaceID     string
	coreBaseURL string
	expiresAt   time.Time
	consumed    bool
	issuedAt    time.Time
}

type ticketStore struct {
	mu      sync.Mutex
	tickets map[string]*ticketRecord
}

func newTicketStore() *ticketStore {
	return &ticketStore{tickets: make(map[string]*ticketRecord)}
}

func (s *ticketStore) issue(instanceID, spaceID, coreBaseURL string, now time.Time, ttl time.Duration) (string, time.Time, error) {
	raw, err := randomToken(32)
	if err != nil {
		return "", time.Time{}, err
	}
	expires := now.Add(ttl)
	rec := &ticketRecord{
		digest:      digestToken(raw),
		instanceID:  instanceID,
		spaceID:     spaceID,
		coreBaseURL: coreBaseURL,
		expiresAt:   expires,
		issuedAt:    now,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tickets {
		if !now.Before(v.expiresAt) {
			delete(s.tickets, k)
		}
	}
	s.tickets[rec.digest] = rec
	return raw, expires, nil
}

// redeem atomically consumes a ticket. Concurrent callers for the same ticket
// receive at most one success.
func (s *ticketStore) redeem(raw string, now time.Time) (ticketRecord, bool) {
	if raw == "" {
		return ticketRecord{}, false
	}
	digest := digestToken(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.tickets[digest]
	if !ok {
		return ticketRecord{}, false
	}
	if rec.consumed {
		return ticketRecord{}, false
	}
	if !now.Before(rec.expiresAt) {
		delete(s.tickets, digest)
		return ticketRecord{}, false
	}
	rec.consumed = true
	copy := *rec
	return copy, true
}

type sessionRecord struct {
	id          string
	instanceID  string
	spaceID     string
	coreBaseURL string
	createdAt   time.Time
	lastSeenAt  time.Time
	csrf        string
	writeSeq    int64
	lastWriteAt time.Time
}

type sessionSnapshot struct {
	id          string
	instanceID  string
	spaceID     string
	coreBaseURL string
	csrf        string
	createdAt   time.Time
	lastSeenAt  time.Time
	writeSeq    int64
	lastWriteAt time.Time
}

type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]*sessionRecord
}

func newSessionStore() *sessionStore {
	return &sessionStore{sessions: make(map[string]*sessionRecord)}
}

func (s *sessionStore) create(instanceID, spaceID, coreBaseURL string, now time.Time) (string, sessionSnapshot, error) {
	raw, err := randomToken(32)
	if err != nil {
		return "", sessionSnapshot{}, err
	}
	csrf, err := randomToken(32)
	if err != nil {
		return "", sessionSnapshot{}, err
	}
	idRaw, err := randomToken(16)
	if err != nil {
		return "", sessionSnapshot{}, err
	}
	rec := &sessionRecord{
		id:          "ms_" + idRaw,
		instanceID:  instanceID,
		spaceID:     spaceID,
		coreBaseURL: coreBaseURL,
		createdAt:   now,
		lastSeenAt:  now,
		csrf:        csrf,
	}
	s.mu.Lock()
	for k, v := range s.sessions {
		// Opportunistic cleanup of clearly dead records.
		if now.Sub(v.createdAt) >= DefaultSessionLifetime+time.Hour {
			delete(s.sessions, k)
		}
	}
	s.sessions[digestToken(raw)] = rec
	s.mu.Unlock()
	return raw, snapshotOf(rec), nil
}

func snapshotOf(rec *sessionRecord) sessionSnapshot {
	return sessionSnapshot{
		id:          rec.id,
		instanceID:  rec.instanceID,
		spaceID:     rec.spaceID,
		coreBaseURL: rec.coreBaseURL,
		csrf:        rec.csrf,
		createdAt:   rec.createdAt,
		lastSeenAt:  rec.lastSeenAt,
		writeSeq:    rec.writeSeq,
		lastWriteAt: rec.lastWriteAt,
	}
}

// lookup validates idle and absolute expiry, then slides lastSeenAt.
func (s *sessionStore) lookup(raw string, now time.Time, idle, maxLifetime time.Duration) (sessionSnapshot, bool) {
	if raw == "" {
		return sessionSnapshot{}, false
	}
	key := digestToken(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.sessions[key]
	if !ok {
		return sessionSnapshot{}, false
	}
	if !now.Before(rec.createdAt.Add(maxLifetime)) || !now.Before(rec.lastSeenAt.Add(idle)) {
		delete(s.sessions, key)
		return sessionSnapshot{}, false
	}
	rec.lastSeenAt = now
	return snapshotOf(rec), true
}

// reuse validates that raw references a still-active session bound to the exact
// same (instanceID, spaceID, coreBaseURL) tuple, sliding its idle timer while
// keeping the session ID and CSRF token intact so sibling tabs are not kicked.
func (s *sessionStore) reuse(raw, instanceID, spaceID, coreBaseURL string, now time.Time, idle, maxLifetime time.Duration) (sessionSnapshot, bool) {
	if raw == "" {
		return sessionSnapshot{}, false
	}
	key := digestToken(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.sessions[key]
	if !ok {
		return sessionSnapshot{}, false
	}
	if !now.Before(rec.createdAt.Add(maxLifetime)) || !now.Before(rec.lastSeenAt.Add(idle)) {
		delete(s.sessions, key)
		return sessionSnapshot{}, false
	}
	if rec.instanceID != instanceID || rec.spaceID != spaceID || rec.coreBaseURL != coreBaseURL {
		return sessionSnapshot{}, false
	}
	rec.lastSeenAt = now
	return snapshotOf(rec), true
}

// alive reports whether the session with this id is still inside its idle and
// absolute lifetime. Unlike lookup it does not slide the idle timer: the
// pre-R06 re-check is not user activity and must not keep a session alive.
func (s *sessionStore) alive(id string, now time.Time, idle, maxLifetime time.Duration) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.sessions {
		if rec.id != id {
			continue
		}
		if !now.Before(rec.createdAt.Add(maxLifetime)) || !now.Before(rec.lastSeenAt.Add(idle)) {
			return false
		}
		return true
	}
	return false
}

func (s *sessionStore) recordWrite(raw string, now time.Time) (int64, time.Time, bool) {
	key := digestToken(raw)
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.sessions[key]
	if !ok {
		return 0, time.Time{}, false
	}
	rec.writeSeq++
	rec.lastWriteAt = now
	return rec.writeSeq, rec.lastWriteAt, true
}

func (s *sessionStore) delete(raw string) {
	if raw == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, digestToken(raw))
	s.mu.Unlock()
}

func (s *sessionStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// signingCanonical is the string covered by the installation-bound HMAC
// signature on the loopback ticket endpoint.
func signingCanonical(method, path, timestamp, nonce string, body []byte) string {
	sum := sha256.Sum256(body)
	return method + "\n" + path + "\n" + timestamp + "\n" + nonce + "\n" + hex.EncodeToString(sum[:])
}

func signInstallationRequest(secret, method, path, timestamp, nonce string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingCanonical(method, path, timestamp, nonce, body)))
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyInstallationSignature(secret, method, path, timestamp, nonce string, body []byte, signature string) bool {
	expected := signInstallationRequest(secret, method, path, timestamp, nonce, body)
	return hmac.Equal([]byte(expected), []byte(signature))
}

type nonceGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newNonceGuard() *nonceGuard {
	return &nonceGuard{seen: make(map[string]time.Time)}
}

// use returns false when the instance nonce was already used inside the replay
// window.
func (g *nonceGuard) use(instanceID, nonce string, now time.Time, window time.Duration) bool {
	if window <= 0 {
		window = defaultReplayWindow
	}
	key := instanceID + "\x00" + nonce
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, exp := range g.seen {
		if !now.Before(exp) {
			delete(g.seen, k)
		}
	}
	if exp, ok := g.seen[key]; ok && now.Before(exp) {
		return false
	}
	g.seen[key] = now.Add(window)
	return true
}

func validNonce(nonce string) bool {
	if len(nonce) < 8 || len(nonce) > 128 {
		return false
	}
	for i := 0; i < len(nonce); i++ {
		c := nonce[i]
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func equalCSRF(expected, supplied string) bool {
	if expected == "" || supplied == "" || len(expected) != len(supplied) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(supplied)) == 1
}
