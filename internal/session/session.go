// Package session keeps the browser session on disk; only a human can replace it.
package session

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/atomicfile"
)

var ErrMissing = errors.New("session: no session imported yet")

// The NextAuth cookie is encrypted and holds the refresh token, so the browser never sees one.
const DefaultCookieName = "__Secure-next-auth.session-token"

type Session struct {
	CookieName string `json:"cookie_name"`
	// CookieValue is the durable half: access tokens are minted from it.
	CookieValue string `json:"cookie_value"`
	AccessToken string `json:"access_token,omitempty"`

	DeviceID string `json:"device_id,omitempty"`
	UserID   string `json:"user_id,omitempty"`
	// Nickname is the name on the Wallapop profile.
	Nickname string `json:"nickname,omitempty"`

	ImportedAt time.Time `json:"imported_at"`
	RenewedAt  time.Time `json:"renewed_at,omitempty"`
	// After Expires a human has to import a new cookie.
	Expires time.Time `json:"expires,omitempty"`
}

type Store struct {
	path string
	mu   sync.RWMutex
	cur  *Session
	// unsaved is a renewed session the disk refused, minted from the cookie in unsavedFrom.
	unsaved     *Session
	unsavedFrom string
}

func NewStore(dir string) *Store {
	return &Store{path: filepath.Join(dir, "session.json")}
}

func (s *Store) Path() string { return s.path }

func (s *Store) dir() string { return filepath.Dir(s.path) }

func (s *Store) Load() (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, err
	}
	var sess Session
	if err := json.Unmarshal(raw, &sess); err != nil {
		return nil, fmt.Errorf("reading %s: %w", s.path, err)
	}
	if strings.TrimSpace(sess.CookieValue) == "" {
		return nil, fmt.Errorf("%s carries no session cookie", s.path)
	}
	if sess.CookieName == "" {
		sess.CookieName = DefaultCookieName
	}
	s.cur = &sess
	return &sess, nil
}

func (s *Store) Save(sess *Session) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return s.write(sess)
}

// Delete waits for a renewal under way, which could write the session again.
func (s *Store) Delete() error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cur, s.unsaved = nil, nil
	for _, path := range []string{s.path, s.path + atomicfile.Temporary} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// lock is taken on the folder, not on the file: the file is replaced on every write. It also keeps
// out other processes, like a session import while the server runs.
func (s *Store) lock() (unlock func(), err error) {
	dir := s.dir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("locking %s: %w", dir, err)
	}
	return func() { f.Close() }, nil
}

// write needs the lock held.
func (s *Store) write(sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.Write(s.path, raw); err != nil {
		return fmt.Errorf("saving the session: %w", err)
	}
	s.cur, s.unsaved = sess, nil
	return nil
}

func (s *Store) keepUnsaved(sess *Session, mintedFrom string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unsaved, s.unsavedFrom = sess, mintedFrom
}

// latest needs the lock held. It reads the file, not the memory: another process may have imported or
// renewed the session. An unsaved one is saved first, unless the file has moved on from its cookie.
func (s *Store) latest() (*Session, error) {
	stored, err := s.Load()
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	unsaved, from := s.unsaved, s.unsavedFrom
	s.mu.RUnlock()
	if unsaved == nil || stored.CookieValue != from {
		return stored, nil
	}
	return unsaved, s.write(unsaved)
}

func (s *Store) AccessToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.cur == nil {
		return ""
	}
	return s.cur.AccessToken
}

// Renewal is what the site answers when a session is renewed. An empty Cookie means it did not roll.
type Renewal struct {
	Access  string
	Cookie  string
	Expires time.Time
}

// Renew replaces the access token the caller used, one renewal at a time: each one rolls the cookie,
// so two at once would lose one. It mints nothing when the stored token is already another, good one.
func (s *Store) Renew(ctx context.Context, used string, mint func(ctx context.Context, cookieName, cookieValue string) (Renewal, error)) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	cur, err := s.latest()
	if err != nil {
		return err
	}
	if cur.AccessToken != used && !cur.accessSpent() {
		return nil
	}

	// A disk that takes no writes has to show now, not once the cookie has rolled.
	if err := s.write(cur); err != nil {
		return err
	}
	// Not cancellable: the cookie may have rolled already, and dropping the answer would lose it.
	renewal, err := mint(context.WithoutCancel(ctx), cur.CookieName, cur.CookieValue)
	if err != nil {
		return err
	}
	next := *cur
	next.AccessToken = renewal.Access
	next.RenewedAt = time.Now()
	if renewal.Cookie != "" {
		next.CookieValue = renewal.Cookie
	}
	if !renewal.Expires.IsZero() {
		next.Expires = renewal.Expires
	}
	next.fillFromClaims()
	if err := s.write(&next); err != nil {
		s.keepUnsaved(&next, cur.CookieValue)
		return err
	}
	return nil
}

func (s *Store) SetNickname(name string) error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()

	cur, err := s.latest()
	if err != nil {
		return err
	}
	if name == "" || name == cur.Nickname {
		return nil
	}
	next := *cur
	next.Nickname = name
	return s.write(&next)
}

func (s *Store) AccessSpent() bool {
	cur := s.Current()
	return cur == nil || cur.accessSpent()
}

func (s *Store) Current() *Session {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cur
}

// The token is read, never validated: device_id goes back as x-deviceid, exp says when to renew.
type Claims struct {
	Exp      int64  `json:"exp"`
	Iat      int64  `json:"iat"`
	AuthTime int64  `json:"auth_time"`
	Sub      string `json:"sub"`
	Iss      string `json:"iss"`
	Azp      string `json:"azp"`
	DeviceID string `json:"device_id"`
}

func (s *Session) Claims() (Claims, bool) {
	parts := strings.Split(s.AccessToken, ".")
	if len(parts) < 2 {
		return Claims{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Claims{}, false
	}
	var claims Claims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return Claims{}, false
	}
	return claims, claims.Exp != 0
}

func (s *Session) ExpiresAt() (time.Time, bool) {
	claims, ok := s.Claims()
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

func (s *Session) TimeLeft() (time.Duration, bool) {
	exp, ok := s.ExpiresAt()
	if !ok {
		return 0, false
	}
	return time.Until(exp), true
}

// An unreadable token is left to the API to judge.
func (s *Session) accessSpent() bool {
	if s.AccessToken == "" {
		return true
	}
	left, ok := s.TimeLeft()
	return ok && left <= time.Minute
}

func (s *Session) Renewable() (time.Duration, bool) {
	if s.Expires.IsZero() {
		return 0, false
	}
	return time.Until(s.Expires), true
}

// The token claim covers a session whose cookie was imported on its own.
func (s *Session) Device() string {
	if s.DeviceID != "" {
		return s.DeviceID
	}
	if claims, ok := s.Claims(); ok {
		return claims.DeviceID
	}
	return ""
}

func New(cookieValue string) *Session {
	return &Session{
		CookieName:  DefaultCookieName,
		CookieValue: squeeze(cookieValue),
		ImportedAt:  time.Now(),
	}
}

// squeeze joins a cookie copied in several lines: it has no spaces of its own.
func squeeze(text string) string { return strings.Join(strings.Fields(text), "") }

// Parse accepts the bare value, a name=value pair from DevTools, or a JSON object.
func Parse(input string) (*Session, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, errors.New("session: nothing to import")
	}

	if strings.HasPrefix(input, "{") {
		var raw struct {
			CookieValue  string `json:"cookie_value"`
			SessionToken string `json:"session_token"`
			NextAuth     string `json:"__Secure-next-auth.session-token"`
		}
		if err := json.Unmarshal([]byte(input), &raw); err != nil {
			return nil, fmt.Errorf("session: that JSON did not parse: %w", err)
		}
		value := firstOf(raw.CookieValue, raw.SessionToken, raw.NextAuth)
		if value == "" {
			return nil, errors.New("session: the JSON names no session cookie")
		}
		return New(value), nil
	}

	sess := New(input)
	if name, value, found := strings.Cut(sess.CookieValue, "="); found && strings.HasPrefix(name, "__") {
		sess.CookieName, sess.CookieValue = name, value
	}
	// A NextAuth cookie is an encrypted JWE: five dot-separated parts.
	if strings.Count(sess.CookieValue, ".") != 4 {
		return nil, errors.New("session: that does not look like a NextAuth session cookie (expected five dot-separated parts)")
	}
	return sess, nil
}

var (
	// wholeToken is a text that is only a NextAuth cookie, with or without its name.
	wholeToken = regexp.MustCompile(`^(__[\w.-]+=)?"?[\w-]+(\.[\w-]*){3}\.[\w-]+"?;?$`)
	tokenHead  = regexp.MustCompile(`eyJ[\w-]{10,}(\.[\w-]*){2,}`)
	// longRun may be a piece of one: Telegram splits a long message.
	longRun = regexp.MustCompile(`[\w.-]{120,}`)
	link    = regexp.MustCompile(`https?://\S+`)
	digit   = regexp.MustCompile(`[0-9]`)
	lower   = regexp.MustCompile(`[a-z]`)
	upper   = regexp.MustCompile(`[A-Z]`)
)

const (
	// shortestToken is far below a real cookie, of some 3,600 characters, and above a text with four dots.
	shortestToken = 100
	// brokenWord is longer than the words of any language, on average.
	brokenWord = 20
)

// Looks says whether a text has a session in it. Parse alone would take four sentences for one.
func Looks(text string) bool {
	text = strings.TrimSpace(text)
	if words := strings.Fields(text); len(words) > 1 {
		if whole := squeeze(text); len(whole) >= brokenWord*len(words) && Looks(whole) {
			return true
		}
	}
	if strings.HasPrefix(text, "{") {
		if _, err := Parse(text); err == nil {
			return true
		}
	}
	if strings.Contains(text, "next-auth.session-token") || tokenHead.MatchString(text) ||
		(len(text) >= shortestToken && wholeToken.MatchString(text) && lower.MatchString(text)) {
		return true
	}
	text = link.ReplaceAllString(text, "")
	return slices.ContainsFunc(longRun.FindAllString(text, -1), func(run string) bool {
		return digit.MatchString(run) && lower.MatchString(run) && upper.MatchString(run)
	})
}

func (s *Session) fillFromClaims() {
	claims, ok := s.Claims()
	if !ok {
		return
	}
	if s.DeviceID == "" {
		s.DeviceID = claims.DeviceID
	}
	if s.UserID == "" {
		s.UserID = claims.Sub
	}
}

func firstOf(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
