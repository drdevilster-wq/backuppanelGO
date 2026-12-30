package target

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

var ErrPBSConfigMissing = errors.New("target: PBS configuration is absent")

// pbsDatastore is one datastore section of datastore.cfg.
type pbsDatastore struct {
	Name string
	Path string
}

// readDatastores reads the PBS datastore configuration. An absent, unreadable
// or invalid file is an error: without it no path can be proven free of PBS.
func readDatastores(file string) ([]pbsDatastore, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrPBSConfigMissing, file)
	}
	if err != nil {
		return nil, fmt.Errorf("target: cannot read %s: %w", file, err)
	}
	datastores, err := parseDatastores(raw)
	if err != nil {
		return nil, fmt.Errorf("target: invalid PBS configuration %s: %w", file, err)
	}
	return datastores, nil
}

// parseDatastores reads the Proxmox section format: "datastore: name" at the
// left margin, "key value" lines indented below it, # comments. Only the
// path of a datastore matters here; a file that does not follow the format
// is rejected as a whole.
func parseDatastores(raw []byte) ([]pbsDatastore, error) {
	var stores []pbsDatastore
	current := -1
	names := make(map[string]bool)
	for number, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			kind, name, _ := strings.Cut(line, ":")
			name = strings.TrimSpace(name)
			if kind != "datastore" || name == "" || strings.ContainsAny(name, " \t") || names[name] {
				return nil, fmt.Errorf("line %d: %q is not a new datastore section", number+1, line)
			}
			names[name] = true
			stores = append(stores, pbsDatastore{Name: name})
			current = len(stores) - 1
			continue
		}
		property := strings.TrimLeft(line, " \t")
		key, value := property, ""
		if at := strings.IndexAny(property, " \t"); at >= 0 {
			key, value = property[:at], strings.TrimSpace(property[at+1:])
		}
		if current < 0 {
			return nil, fmt.Errorf("line %d: property %q before any datastore section", number+1, key)
		}
		if key != "path" {
			continue
		}
		if !isStrictPath(value) {
			return nil, fmt.Errorf("line %d: datastore %q has no strict path", number+1, stores[current].Name)
		}
		if stores[current].Path != "" {
			return nil, fmt.Errorf("line %d: datastore %q has two paths", number+1, stores[current].Name)
		}
		// The value is already strict, so cleaning it changes nothing; it must
		// not run before the check, or ".." would be folded away.
		stores[current].Path = value
	}
	for _, store := range stores {
		if store.Path == "" {
			return nil, fmt.Errorf("datastore %q has no path", store.Name)
		}
	}
	return stores, nil
}
