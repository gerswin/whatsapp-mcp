package uploads

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUploadLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	// Leftovers of a previous run are not served again.
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "up_old"), []byte("x"), 0o600)

	s, err := Open(dir, 15*time.Minute)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "up_old")); !os.IsNotExist(err) {
		t.Fatal("leftover file survived Open")
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }

	slot, err := s.Reserve("a")
	if err != nil || !strings.HasPrefix(slot.ID, "up_") || len(slot.ID) != 35 {
		t.Fatalf("Reserve = %+v %v", slot, err)
	}
	if _, _, err := s.Read("a", slot.ID); err == nil {
		t.Fatal("an empty slot was readable")
	}
	if _, err := s.Receive(slot.ID, strings.NewReader(""), "a.txt", ""); err == nil {
		t.Fatal("an empty file was accepted")
	}

	// A failed upload leaves the slot usable.
	info, err := s.Receive(slot.ID, strings.NewReader("hola"), `C:\docs\nota.txt`, " text/plain ")
	if err != nil || info.Size != 4 || info.Filename != "nota.txt" || info.Mime != "text/plain" {
		t.Fatalf("Receive = %+v %v", info, err)
	}
	if _, err := s.Receive(slot.ID, strings.NewReader("otra"), "b.txt", ""); !errors.Is(err, ErrFilled) {
		t.Fatalf("second Receive = %v, want ErrFilled", err)
	}

	if _, _, err := s.Read("b", slot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read from another account = %v, want ErrNotFound", err)
	}
	if data, _, err := s.Read("a", slot.ID); err != nil || string(data) != "hola" {
		t.Fatalf("Read = %q %v", data, err)
	}

	// Expired slots disappear together with their file.
	now = now.Add(16 * time.Minute)
	if _, _, err := s.Read("a", slot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read after expiry = %v, want ErrNotFound", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("%d files left after expiry", len(left))
	}
	if _, err := s.Receive(slot.ID, strings.NewReader("tarde"), "c.txt", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Receive after expiry = %v, want ErrNotFound", err)
	}
}

func TestUploadLimits(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "uploads"), time.Minute)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var last Info
	for i := 0; i < MaxPending; i++ {
		if last, err = s.Reserve("a"); err != nil {
			t.Fatalf("Reserve %d: %v", i, err)
		}
	}
	if _, err := s.Reserve("a"); err == nil {
		t.Fatal("an account went over its pending uploads")
	}
	// The cap is per account, and sending frees a slot.
	if _, err := s.Reserve("b"); err != nil {
		t.Fatalf("Reserve for another account: %v", err)
	}
	s.Delete(last.ID)
	if _, err := s.Reserve("a"); err != nil {
		t.Fatalf("Reserve after Delete: %v", err)
	}

	s.DeleteAccount("a")
	if _, _, err := s.Read("a", last.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Read after DeleteAccount = %v", err)
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

func TestUploadTooLarge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "uploads")
	s, err := Open(dir, time.Minute)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	slot, _ := s.Reserve("a")
	if _, err := s.Receive(slot.ID, endless{}, "big.bin", ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("Receive = %v, want ErrTooLarge", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the oversized file was kept (%d files)", len(left))
	}
}
