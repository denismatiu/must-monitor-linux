package monitor

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// writeAtomically writes via a temp file, fsync and rename: this machine may lose power at any
// moment, and that must never leave a half-written or empty file.
func writeAtomically(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

func appendFile(path, s string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(s)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Store is a small struct kept in a JSON file. With an empty path it lives in memory only.
type Store[T any] struct {
	mu   sync.Mutex
	path string
	v    T
}

// openStore loads path over the defaults. An unreadable file is set aside, not overwritten.
func openStore[T any](path string, def T) (*Store[T], error) {
	s := &Store[T]{path: path, v: def}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	v := def
	if err := json.Unmarshal(data, &v); err != nil {
		os.Rename(path, path+".bad")
		return s, err
	}
	s.v = v
	return s, nil
}

func (s *Store[T]) Get() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}

// Update changes the value and saves it. The new value is used even if saving failed.
func (s *Store[T]) Update(f func(*T)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(&s.v)
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.v, "", "  ")
	if err == nil {
		err = writeAtomically(s.path, append(data, '\n'))
	}
	if err != nil {
		log.Printf("cannot save %s: %v", s.path, err)
	}
	return err
}
