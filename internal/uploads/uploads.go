// Package uploads holds files on their way from the user's machine to
// WhatsApp. An assistant has no way to hand a local file to a tool, so it
// reserves a slot through the MCP session, the file is posted to the slot's
// one-time URL, and send_media then refers to it by id.
package uploads

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBytes is the largest file a slot accepts, the same limit as files
	// fetched from a URL.
	MaxBytes = 64 << 20
	// MaxPending is how many slots an account may hold at once, which
	// bounds the disk a single account can take.
	MaxPending = 20

	idPrefix = "up_"
)

var (
	// ErrNotFound covers ids that never existed, expired or belong to
	// another account: callers must not be able to tell them apart.
	ErrNotFound = errors.New("that upload does not exist or has expired")
	// ErrFilled is returned when a slot already received its file.
	ErrFilled = errors.New("a file was already uploaded to this address")
	// ErrTooLarge is returned for files over MaxBytes.
	ErrTooLarge = errors.New("the file is larger than 64 MB")
)

// Info describes an uploaded file.
type Info struct {
	ID       string
	Filename string
	// Mime is what the uploader declared; it is not verified.
	Mime    string
	Size    int64
	Expires time.Time
}

type slot struct {
	account string
	info    Info
	state   int // empty, receiving or ready
}

const (
	empty = iota
	receiving
	ready
)

// Store keeps the files on disk and what is known about them in memory, so
// nothing survives a restart.
type Store struct {
	dir string
	ttl time.Duration
	now func() time.Time

	mu    sync.Mutex
	slots map[string]*slot
}

// Open prepares dir, removing whatever a previous run left in it.
func Open(dir string, ttl time.Duration) (*Store, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("clear uploads directory: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create uploads directory: %w", err)
	}
	return &Store{dir: dir, ttl: ttl, now: time.Now, slots: map[string]*slot{}}, nil
}

// Reserve creates an empty slot for account. Its id is unguessable: whoever
// holds it can upload one file to it, and nothing else.
func (s *Store) Reserve(account string) (Info, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Info{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()

	pending := 0
	for _, sl := range s.slots {
		if sl.account == account {
			pending++
		}
	}
	if pending >= MaxPending {
		return Info{}, fmt.Errorf("this account already has %d uploads waiting; send them or let them expire first", pending)
	}

	info := Info{ID: idPrefix + hex.EncodeToString(raw), Expires: s.now().Add(s.ttl)}
	s.slots[info.ID] = &slot{account: account, info: info}
	return info, nil
}

// Receive stores the file of a reserved slot. A slot takes one file.
func (s *Store) Receive(id string, r io.Reader, filename, mime string) (Info, error) {
	s.mu.Lock()
	s.sweepLocked()
	sl, ok := s.slots[id]
	if !ok {
		s.mu.Unlock()
		return Info{}, ErrNotFound
	}
	if sl.state != empty {
		s.mu.Unlock()
		return Info{}, ErrFilled
	}
	sl.state = receiving
	s.mu.Unlock()

	size, err := s.write(id, r)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		sl.state = empty
		os.Remove(s.path(id))
		return Info{}, err
	}
	// The slot may have expired while the file was arriving.
	if s.slots[id] != sl {
		os.Remove(s.path(id))
		return Info{}, ErrNotFound
	}
	sl.state = ready
	sl.info.Size = size
	sl.info.Mime = strings.TrimSpace(mime)
	// Only the last element: the name is shown to the recipient, never
	// used as a path.
	sl.info.Filename = filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if sl.info.Filename == "." || sl.info.Filename == "/" {
		sl.info.Filename = ""
	}
	return sl.info, nil
}

func (s *Store) write(id string, r io.Reader) (int64, error) {
	f, err := os.OpenFile(s.path(id), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	size, err := io.Copy(f, io.LimitReader(r, MaxBytes+1))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	switch {
	case err != nil:
		return 0, fmt.Errorf("could not store the file: %w", err)
	case size == 0:
		return 0, errors.New("the uploaded file is empty")
	case size > MaxBytes:
		return 0, ErrTooLarge
	}
	return size, nil
}

// Read returns an uploaded file. The id must belong to account.
func (s *Store) Read(account, id string) ([]byte, Info, error) {
	s.mu.Lock()
	s.sweepLocked()
	sl, ok := s.slots[id]
	if !ok || sl.account != account {
		s.mu.Unlock()
		return nil, Info{}, ErrNotFound
	}
	if sl.state != ready {
		s.mu.Unlock()
		return nil, Info{}, errors.New("no file has been uploaded to that upload_id yet")
	}
	info := sl.info
	s.mu.Unlock()

	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, Info{}, ErrNotFound
	}
	return data, info, nil
}

// Delete drops a slot and its file, once it has been sent.
func (s *Store) Delete(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.slots[id]; ok {
		delete(s.slots, id)
		os.Remove(s.path(id))
	}
}

// DeleteAccount drops everything an account has waiting.
func (s *Store) DeleteAccount(account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, sl := range s.slots {
		if sl.account == account {
			delete(s.slots, id)
			os.Remove(s.path(id))
		}
	}
}

// Sweep removes expired slots. Every other call sweeps too; this is for the
// files nobody comes back for.
func (s *Store) Sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
}

func (s *Store) sweepLocked() {
	now := s.now()
	for id, sl := range s.slots {
		if now.After(sl.info.Expires) {
			delete(s.slots, id)
			os.Remove(s.path(id))
		}
	}
}

// path is safe to build from id: ids only reach it after a map lookup, and
// the map only holds ids generated here.
func (s *Store) path(id string) string { return filepath.Join(s.dir, id) }
