package target

// MountPoint is one entry of the mount table.
type MountPoint struct {
	ID      string // mount ID
	Device  string // "major:minor"
	Root    string // directory of the filesystem that is mounted
	Point   string // where it is mounted
	Options string // per-mount options, rw,relatime,...
	FSType  string
	Source  string // device name as it was passed to mount(2)
	Super   string // superblock options, rw,...
}

// Datastore is one PBS datastore of datastore.cfg.
type Datastore struct {
	Name string
	Path string
}

// State is the read-only host state that other packages need to reason
// about mount points, read the way Check reads it.
type State struct {
	Mounts     []MountPoint
	Datastores []Datastore
}

// ReadState reads the mount table and the PBS datastore configuration. An
// absent, unreadable or invalid PBS configuration is an error: without it
// no path can be proven free of PBS.
func ReadState() (State, error) {
	mounts, err := readMounts(MountInfoPath)
	if err != nil {
		return State{}, err
	}
	datastores, err := readDatastores(PBSConfigPath)
	if err != nil {
		return State{}, err
	}
	state := State{Datastores: make([]Datastore, len(datastores)), Mounts: make([]MountPoint, len(mounts))}
	for i, store := range datastores {
		state.Datastores[i] = Datastore{Name: store.Name, Path: store.Path}
	}
	for i, mount := range mounts {
		state.Mounts[i] = MountPoint{
			ID: mount.ID, Device: mount.Device, Root: mount.Root, Point: mount.Point,
			Options: mount.Options, FSType: mount.FSType, Source: mount.Source, Super: mount.Super,
		}
	}
	return state, nil
}

// Intersects reports whether both strict paths are equal or one lies inside
// the other. Paths are compared by component: git and git-old do not
// intersect. A path that is not strict intersects with everything: it names
// nothing that can be trusted.
func Intersects(a, b string) bool {
	if !isStrictPath(a) || !isStrictPath(b) {
		return true
	}
	return intersects(a, b)
}

// IsStrictPath reports whether text is an absolute path without ".", "..",
// empty components, a trailing slash or control characters.
func IsStrictPath(text string) bool {
	return isStrictPath(text)
}
