// Package auth provides the single-operator account, sessions and login
// throttling for the operator API.
//
// The account is stored in a 0600 JSON file holding a PBKDF2-HMAC-SHA256
// hash (600,000 iterations, 16-byte salt). First-run setup requires a random
// setup token that the server prints to its own log; without it, nobody who
// merely reaches the port can claim the instance. Sessions live in memory:
// a restart signs everyone out, which is intentional for a single-operator
// self-hosted service.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

const iterations = 600_000

var (
	ErrNotSetUp        = errors.New("operator account is not set up")
	ErrAlreadySetUp    = errors.New("operator account already exists")
	ErrBadSetupToken   = errors.New("setup token is not valid")
	ErrBadCredentials  = errors.New("username or password is incorrect")
	ErrThrottled       = errors.New("too many failed sign-in attempts; wait and try again")
	ErrWeakPassword    = errors.New("password must be 12 to 256 characters")
	ErrInvalidUsername = errors.New("username must be 1 to 64 characters")
	ErrPermissions     = errors.New("account file permissions are too broad")
)

type account struct {
	Version    int    `json:"version"`
	Username   string `json:"username"`
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	Iterations int    `json:"iterations"`
	CreatedAt  int64  `json:"created_at"`
}

type Session struct {
	Username string
	Created  time.Time
	LastSeen time.Time
	CSRF     string
}

type failure struct {
	count int
	until time.Time
}

type Service struct {
	mu         sync.Mutex
	path       string
	acct       *account
	setupToken string
	sessions   map[string]*Session
	failures   map[string]*failure
	Idle       time.Duration
	Absolute   time.Duration
}

// Open loads the account file at path (absolute). When no account exists a
// fresh setup token is generated; SetupToken returns it for the server log.
func Open(path string) (*Service, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("account path must be absolute")
	}
	s := &Service{path: path, sessions: map[string]*Session{}, failures: map[string]*failure{},
		Idle: 12 * time.Hour, Absolute: 7 * 24 * time.Hour}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.setupToken = randomHex(16)
		return s, nil
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0:
		return nil, ErrPermissions
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a account
	if err := json.Unmarshal(raw, &a); err != nil || a.Version != 1 || a.Iterations < 100_000 {
		return nil, errors.New("account file is invalid")
	}
	s.acct = &a
	return s, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// SetupToken is empty once an account exists.
func (s *Service) SetupToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setupToken
}

func (s *Service) Configured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.acct != nil
}

func validate(username, password string) error {
	if username == "" || utf8.RuneCountInString(username) > 64 {
		return ErrInvalidUsername
	}
	if n := utf8.RuneCountInString(password); n < 12 || n > 256 {
		return ErrWeakPassword
	}
	return nil
}

func derive(password string, salt []byte, iter int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, iter, 32)
}

// Setup creates the operator account once, given the setup token.
func (s *Service) Setup(token, username, password string, now time.Time) error {
	if err := validate(username, password); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acct != nil {
		return ErrAlreadySetUp
	}
	if s.setupToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(s.setupToken)) != 1 {
		return ErrBadSetupToken
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	hash, err := derive(password, salt, iterations)
	if err != nil {
		return err
	}
	a := &account{Version: 1, Username: username, Salt: base64.StdEncoding.EncodeToString(salt),
		Hash: base64.StdEncoding.EncodeToString(hash), Iterations: iterations, CreatedAt: now.UnixMilli()}
	if err := s.persist(a); err != nil {
		return err
	}
	s.acct, s.setupToken = a, ""
	return nil
}

func (s *Service) persist(a *account) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".account-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

func (s *Service) check(username, password string) bool {
	a := s.acct
	salt, err1 := base64.StdEncoding.DecodeString(a.Salt)
	want, err2 := base64.StdEncoding.DecodeString(a.Hash)
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := derive(password, salt, a.Iterations)
	if err != nil {
		return false
	}
	userOK := subtle.ConstantTimeCompare([]byte(username), []byte(a.Username)) == 1
	return subtle.ConstantTimeCompare(got, want) == 1 && userOK
}

// Login verifies credentials and returns a new session token. Failures are
// throttled per client key: after 5 consecutive failures the client waits
// 1 minute, doubling per further failure up to 15 minutes.
func (s *Service) Login(client, username, password string, now time.Time) (string, *Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acct == nil {
		return "", nil, ErrNotSetUp
	}
	if len(s.failures) > 10_000 {
		// Bound memory under a credential-stuffing flood: forget clients
		// that are not currently locked out.
		for k, v := range s.failures {
			if !now.Before(v.until) {
				delete(s.failures, k)
			}
		}
	}
	f := s.failures[client]
	if f != nil && now.Before(f.until) {
		return "", nil, ErrThrottled
	}
	if !s.check(username, password) {
		if f == nil {
			f = &failure{}
			s.failures[client] = f
		}
		f.count++
		if f.count >= 5 {
			wait := time.Minute << min(f.count-5, 4)
			f.until = now.Add(min(wait, 15*time.Minute))
		}
		return "", nil, ErrBadCredentials
	}
	delete(s.failures, client)
	token := randomHex(32)
	sess := &Session{Username: s.acct.Username, Created: now, LastSeen: now, CSRF: randomHex(16)}
	s.sessions[token] = sess
	return token, sess, nil
}

// Authenticate returns the live session for token and refreshes its idle
// timer.
func (s *Service) Authenticate(token string, now time.Time) (*Session, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return nil, false
	}
	if now.Sub(sess.LastSeen) > s.Idle || now.Sub(sess.Created) > s.Absolute {
		delete(s.sessions, token)
		return nil, false
	}
	sess.LastSeen = now
	cp := *sess
	return &cp, true
}

func (s *Service) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// ChangePassword requires the current password and ends every session.
func (s *Service) ChangePassword(current, next string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.acct == nil {
		return ErrNotSetUp
	}
	if err := validate(s.acct.Username, next); err != nil {
		return err
	}
	if !s.check(s.acct.Username, current) {
		return ErrBadCredentials
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	hash, err := derive(next, salt, iterations)
	if err != nil {
		return err
	}
	a := *s.acct
	a.Salt, a.Hash, a.Iterations = base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(hash), iterations
	if err := s.persist(&a); err != nil {
		return err
	}
	s.acct = &a
	s.sessions = map[string]*Session{}
	return nil
}
