// Package workfiles serves files saved by web artworks on the FF1 to any
// browser on the same Wi-Fi, gated by an unguessable capability token carried
// in the QR code shown on screen (feral-file#3671).
package workfiles

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTokenTTL bounds how long a scanned QR code link remains valid
	// after its last use, so a collector who hid the QR on screen can still
	// finish downloading saved files.
	DefaultTokenTTL = 30 * time.Minute

	defaultMaxTokens = 16
	tokenByteLength  = 16
)

var (
	ErrInvalidWorkKey  = errors.New("workfiles: invalid work key")
	ErrInvalidFilename = errors.New("workfiles: invalid filename")
)

// Session binds one unguessable capability token to a work's folder.
// While Pinned is true (the QR code is on screen), the session never expires;
// once released (hideFiles or work switch), ExpiresAt grants a grace window so
// a collector who already scanned the code can finish downloading.
type Session struct {
	Token     string
	WorkKey   string
	Title     string
	Pinned    bool
	CreatedAt time.Time
	ExpiresAt time.Time
}

// FileEntry describes one saved regular file inside a work's folder.
type FileEntry struct {
	Name    string
	Size    int64
	ModTime time.Time
	IsImage bool
}

// Store manages capability tokens and safe read-only access to per-work folders.
type Store struct {
	rootDir   string
	ttl       time.Duration
	maxTokens int
	now       func() time.Time

	mu       sync.Mutex
	sessions map[string]Session
}

// NewStore returns a Store rooted at rootDir.
func NewStore(rootDir string) *Store {
	return &Store{
		rootDir:   rootDir,
		ttl:       DefaultTokenTTL,
		maxTokens: defaultMaxTokens,
		now:       time.Now,
		sessions:  make(map[string]Session),
	}
}

// ValidWorkKey reports whether key is a 64-character lowercase hex SHA-256.
func ValidWorkKey(key string) bool {
	if len(key) != 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validFilename rejects path separators, traversal segments, hidden dotfiles,
// and control characters.
func validFilename(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '/' || c == '\\' || c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}

// PreviewContentType returns the MIME type for a safe raster preview image, or
// "" when the extension must not be rendered inline.
func PreviewContentType(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return ""
	}
}

// Mint creates a fresh 128-bit capability token bound to workKey and title.
func (s *Store) Mint(workKey, title string) (string, error) {
	if !ValidWorkKey(workKey) {
		return "", ErrInvalidWorkKey
	}
	var raw [tokenByteLength]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("workfiles: generating token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	s.pruneLocked(now)
	for len(s.sessions) >= s.maxTokens {
		s.evictOldestLocked()
	}
	s.sessions[token] = Session{
		Token:     token,
		WorkKey:   workKey,
		Title:     strings.TrimSpace(title),
		Pinned:    true,
		CreatedAt: now,
		ExpiresAt: now.Add(s.ttl),
	}
	return token, nil
}

// Release unpins token (e.g. when hideFiles() removes the QR from the screen)
// and starts its post-hide grace period.
func (s *Store) Release(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, ok := s.sessions[token]
	if !ok {
		return
	}
	sess.Pinned = false
	sess.ExpiresAt = s.now().Add(s.ttl)
	s.sessions[token] = sess
}

// Lookup resolves an active capability token and extends its sliding expiry.
func (s *Store) Lookup(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	sess, ok := s.sessions[token]
	if !ok {
		return Session{}, false
	}
	if !sess.Pinned && now.After(sess.ExpiresAt) {
		delete(s.sessions, token)
		return Session{}, false
	}
	sess.ExpiresAt = now.Add(s.ttl)
	s.sessions[token] = sess
	return sess, true
}

func (s *Store) pruneLocked(now time.Time) {
	for tok, sess := range s.sessions {
		if !sess.Pinned && now.After(sess.ExpiresAt) {
			delete(s.sessions, tok)
		}
	}
}

func (s *Store) evictOldestLocked() {
	var oldestTok string
	var oldestTime time.Time
	found := false
	// Prefer evicting unpinned sessions so a live on-screen QR is never evicted.
	for _, wantPinned := range []bool{false, true} {
		for tok, sess := range s.sessions {
			if sess.Pinned != wantPinned {
				continue
			}
			if !found || sess.CreatedAt.Before(oldestTime) {
				oldestTok = tok
				oldestTime = sess.CreatedAt
				found = true
			}
		}
		if found {
			delete(s.sessions, oldestTok)
			return
		}
	}
}

// ListFiles returns regular saved files in workKey's folder, newest first.
// A missing folder returns an empty slice and nil error.
func (s *Store) ListFiles(workKey string) ([]FileEntry, error) {
	if !ValidWorkKey(workKey) {
		return nil, ErrInvalidWorkKey
	}
	workDir := filepath.Join(s.rootDir, workKey)
	entries, err := os.ReadDir(workDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	root, err := os.OpenRoot(workDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = root.Close() }()

	files := make([]FileEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name()
		if !validFilename(name) || e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, FileEntry{
			Name:    name,
			Size:    info.Size(),
			ModTime: info.ModTime(),
			IsImage: PreviewContentType(name) != "",
		})
	}

	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModTime.Equal(files[j].ModTime) {
			return files[i].ModTime.After(files[j].ModTime)
		}
		return files[i].Name < files[j].Name
	})
	return files, nil
}

// OpenFile opens one regular saved file inside workKey's folder using
// os.OpenRoot so symlinks and traversal cannot escape the work's folder.
func (s *Store) OpenFile(workKey, name string) (*os.File, os.FileInfo, error) {
	if !ValidWorkKey(workKey) {
		return nil, nil, ErrInvalidWorkKey
	}
	if !validFilename(name) {
		return nil, nil, ErrInvalidFilename
	}
	workDir := filepath.Join(s.rootDir, workKey)
	root, err := os.OpenRoot(workDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		_ = f.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, os.ErrNotExist
	}
	return f, finfo, nil
}
