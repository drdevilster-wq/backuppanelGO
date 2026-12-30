package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"os"
	"path/filepath"
	"sync"
	"unicode/utf8"
)

var (
	ErrConflict    = errors.New("config.json changed outside this store; reload before saving")
	ErrInvalid     = errors.New("invalid config.json")
	ErrPublished   = errors.New("config.json published but durability not confirmed; do not retry blindly")
	ErrUnsupported = errors.New("configuration persistence requires Linux")
)

// Store keeps an immutable, validated snapshot. Each read or transaction
// decodes its own copy, including all pointers and slices.
type Store struct {
	mu   sync.Mutex
	path string
	raw  []byte
}

// Open never creates or repairs a missing file.
func Open(dir string) (*Store, error) { return openStore(dir, false) }

// Create is for explicit first-time initialization. It never replaces a file.
func Create(dir string) (*Store, error) { return openStore(dir, true) }

func ExecutableDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Dir(exe), nil
}
func openStore(dir string, create bool) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, errors.New("expected absolute config directory")
	}
	s := &Store{path: filepath.Join(dir, "config.json")}
	if create {
		data, err := encode(New())
		if err != nil {
			return nil, err
		}
		if err = s.commit(data); err != nil {
			return nil, err
		}
	} else {
		data, err := readPrivate(s.path)
		if err != nil {
			return nil, err
		}
		if _, err = decode(data); err != nil {
			return nil, err
		}
		s.raw = data
	}
	return s, nil
}

func (s *Store) Snapshot() (Config, error) {
	s.mu.Lock()
	raw := s.raw
	s.mu.Unlock()
	var c Config
	err := json.Unmarshal(raw, &c)
	return c, err
}

// Update serializes short in-memory edits and publication. Do network and
// disk discovery before this call, and never call back into the store.
func (s *Store) Update(edit func(*Config) error) error {
	if edit == nil {
		return errors.New("missing config edit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var c Config
	if err := json.Unmarshal(s.raw, &c); err != nil {
		return err
	}
	before := c.NextJobID
	if err := edit(&c); err != nil {
		return err
	}
	if c.NextJobID < before {
		return errors.New("next_job_id cannot decrease")
	}
	data, err := encode(c)
	if err != nil {
		return err
	}
	return s.commit(data)
}
func (s *Store) commit(data []byte) error {
	published, err := publish(s.path, s.raw, data)
	if published {
		s.raw = data
		if err != nil {
			return errors.Join(ErrPublished, err)
		}
	}
	return err
}

func encode(c Config) ([]byte, error) {
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return nil, ErrInvalid
	}
	return append(data, '\n'), nil
}

func decode(data []byte) (Config, error) {
	var c Config
	if !utf8.Valid(data) || !json.Valid(data) {
		return c, ErrInvalid
	}
	// encoding/json otherwise accepts duplicate keys (including case aliases).
	tokens := json.NewDecoder(bytes.NewReader(data))
	tokens.UseNumber()
	if err := checkFields(tokens, ""); err != nil {
		return c, ErrInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		// Decoder diagnostics can contain user input, including a secret.
		return Config{}, fmt.Errorf("%w: unexpected field or value near byte %d", ErrInvalid, dec.InputOffset())
	}
	if err := c.Validate(); err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return c, nil
}

// checkFields enforces the presence of persisted state, including false
// booleans. A missing blocked flag must not silently enable a schedule.
func checkFields(dec *json.Decoder, field string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		switch field {
		case "type", "weekday", "time_utc", "last_scheduled_at", "active_run", "last_success", "scheduled_at", "started_at", "finished_at":
			return nil
		default:
			return ErrInvalid
		}
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		child := field
		if d == '{' {
			k, err := dec.Token()
			if err != nil {
				return err
			}
			child = k.(string)
			if seen[child] || !validKey(child) {
				return ErrInvalid
			}
			seen[child] = true
		}
		if err := checkFields(dec, child); err != nil {
			return err
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if d == '{' {
		var required []string
		switch field {
		case "jobs":
			required = []string{"schedule", "blocked", "last_scheduled_at", "active_run", "last_runs", "last_success"}
		case "schedule":
			required = []string{"enabled", "type", "weekday", "time_utc"}
		}
		for _, key := range required {
			if !seen[key] {
				return ErrInvalid
			}
		}
	}
	return nil
}
func validKey(key string) bool {
	for _, r := range key {
		if r != '_' && (r < 'a' || r > 'z') {
			return false
		}
	}
	return key != ""
}
