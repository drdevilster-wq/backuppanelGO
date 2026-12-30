package transfer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"syscall"
)

// Derive the keep set from the successful copy itself, including unchanged
// entries (-ii). Never use a previous dry run as permission to delete.
type manifest struct {
	compare     bool
	keep        map[string]byte
	files, dirs uint64
	pending     []byte
	summary     *summary
	done        bool
}

var errManifest = errors.New("incomplete or inconsistent mirror manifest")

func newManifest() *manifest { return &manifest{keep: make(map[string]byte)} }

func (m *manifest) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if m.done {
			_, err := m.summary.Write(p)
			return n, err
		}
		line, rest, found := bytes.Cut(p, []byte{'\n'})
		if len(m.pending)+len(line) > 65536 {
			return 0, errManifest
		}
		m.pending = append(m.pending, line...)
		if !found {
			break
		}
		if len(m.pending) == 0 {
			m.done = true
		} else if err := m.add(string(m.pending)); err != nil {
			return 0, err
		}
		m.pending = m.pending[:0]
		p = rest
	}
	return n, nil
}

// rsync escapes control bytes and ambiguous backslashes as backslash,
// hash and three octal digits. Decode once, preserving raw Linux names.
func rawName(s string) string {
	if !strings.Contains(s, `\#`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i+4 < len(s) && s[i:i+2] == `\#` {
			a, c, d := s[i+2]-'0', s[i+3]-'0', s[i+4]-'0'
			if a < 4 && c < 8 && d < 8 {
				b.WriteByte(a<<6 | c<<3 | d)
				i += 4
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func (m *manifest) add(line string) error {
	if len(line) < 13 || line[11] != ' ' {
		return errManifest
	}
	name := rawName(line[12:])
	switch line[1] {
	case 'd':
		if !strings.HasSuffix(name, "/") {
			return errManifest
		}
		name = strings.TrimSuffix(name, "/")
		m.dirs++
	case 'f':
		m.files++
	default:
		return errManifest
	}
	if name == "" || strings.ContainsRune(name, 0) || path.IsAbs(name) || path.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../") || m.keep[name] != 0 {
		return errManifest
	}
	m.keep[name] = line[1]
	if m.compare && line[1] == 'f' {
		switch line[0] {
		case '.': // Content identical, including metadata-only differences.
		case '>', '<':
			if line[2:11] == "+++++++++" {
				m.keep[name] = '+'
			} else {
				m.keep[name] = 'c'
			}
		default:
			return errManifest
		}
	}
	return nil
}

func (m *manifest) validate(s stats) error {
	if !m.done || len(m.pending) > 0 || m.files != s.files || m.dirs != s.dirs || m.keep["."] != 'd' || (!m.compare && len(m.keep) < 2) {
		return errManifest
	}
	return nil
}

func (m *manifest) prune(ctx context.Context, dst *os.File) (uint64, error) {
	var root syscall.Stat_t
	if err := syscall.Fstat(int(dst.Fd()), &root); err != nil {
		return 0, err
	}
	// First verify all expected files exist and have the expected type.
	// Delete only names read locally under a pinned directory, never a path
	// supplied by the sender. Directories are removed only once empty.
	var removed uint64
	for _, apply := range []bool{false, true} {
		var seen int
		var walk func(int, string, string) error
		walk = func(parent int, name, prefix string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			fd, err := syscall.Openat(parent, name, syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
			if err != nil {
				return err
			}
			dir := os.NewFile(uintptr(fd), fmt.Sprintf("/proc/self/fd/%d", fd))
			defer dir.Close()
			var st syscall.Stat_t
			if err = syscall.Fstat(fd, &st); err != nil {
				return err
			}
			if st.Dev != root.Dev {
				return errors.New("nested filesystem in destination")
			}
			for {
				entries, err := dir.ReadDir(256)
				if err == io.EOF {
					return nil
				}
				if err != nil {
					return err
				}
				for _, entry := range entries {
					if err := ctx.Err(); err != nil {
						return err
					}
					rel := prefix + entry.Name()
					kind := m.keep[rel]
					if kind != 0 {
						if kind == 'd' && !entry.IsDir() || kind == 'f' && !entry.Type().IsRegular() {
							return errManifest
						}
						seen++
					}
					if entry.IsDir() {
						if err = walk(fd, entry.Name(), rel+"/"); err != nil {
							return err
						}
					}
					if apply && kind == 0 {
						if err = ctx.Err(); err != nil {
							return err
						}
						if err = os.Remove(dir.Name() + "/" + entry.Name()); err != nil {
							return err
						}
						removed++
					}
				}
			}
		}
		if err := walk(int(dst.Fd()), ".", ""); err != nil {
			return removed, err
		}
		if seen != len(m.keep)-1 {
			return removed, errManifest
		}
	}
	return removed, nil
}
