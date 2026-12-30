package sshsource

import (
	"bytes"
	"context"
	"errors"
	"fmt"
)

// MaxPreviewEntries is how many entries one preview returns at most: the
// first ones the directory gives, of every kind alike.
const MaxPreviewEntries = 10

// Debian ships perl in perl-base. Scalar readdir stops at ten, whereas
// GNU find may buffer the entire directory before producing any output.
const dirNoPerl = 15

// The fixed script receives only the packed path on stdin. Each record
// contains the type, a tab and the raw name, terminated by NUL.
const directoryPrelude = `IFS= read -r n || exit 90
case $n in ''|*[!0-9]*) exit 90 ;; esac
[ "$n" -gt 0 ] || exit 90
d=
got=0
while [ "$got" -lt "$n" ]; do
	IFS= read -r piece || exit 90
	d=$d$piece
	got=$((got + 1))
done
{ [ -e "$d" ] || [ -L "$d" ]; } || { echo not-found >&2; exit 9; }
[ -d "$d" ] || { echo not-a-directory >&2; exit 10; }
cd "$d" 2>/dev/null || { echo cannot-enter >&2; exit 11; }
command -v perl >/dev/null 2>&1 || exit 15
`

const previewScript = directoryPrelude + `perl -T -e '
    use strict;
    opendir(my $dh, ".") or die "opendir: $!\n";
    my $count = 0;
    while ($count < 10) {
        $! = 0;
        my $name = readdir($dh);
        if (!defined $name) {
            die "readdir: $!\n" if $!;
            last;
        }
        next if $name eq "." || $name eq "..";
        lstat($name) or die "lstat: $!\n";
        my $kind = -l _ ? "l" : -d _ ? "d" : -f _ ? "f" : "?";
        print "$kind\t$name\0" or die "write: $!\n";
        ++$count;
    }
    close(STDOUT) or die "flush: $!\n";
' || exit 12
`

// EntryKind is the kind of an entry of a directory.
type EntryKind string

const (
	EntryFile  EntryKind = "file"  // a regular file
	EntryDir   EntryKind = "dir"   // a directory
	EntryLink  EntryKind = "link"  // a symbolic link, whatever it points to: it is not followed
	EntryOther EntryKind = "other" // a device, a FIFO, a socket, or a type the file system does not tell
)

// Entry is one element of a directory as a preview shows it.
type Entry struct {
	Name string    // the name alone, as the directory holds it: not a path
	Kind EntryKind // what the element is, a symbolic link not followed
}

// Preview is what PreviewDirectory returns: the check, and the entries of
// the directory when it was listed.
type Preview struct {
	Result
	Entries []Entry // OK: the first entries of the directory in the order it gave them; none when the directory is empty
}

// PreviewDirectory connects to the source the way a backup would and lists
// one directory of it: up to MaxPreviewEntries of its entries, the first
// ones in the order the directory gives them, hidden ones included, each
// with its name and its kind. Nothing is sorted, descended into, counted,
// copied or written on the server, and a symbolic link is one entry, not
// followed. The enumeration ends with the tenth entry: the rest of the
// directory is not read.
//
// The path, the keys, the consent, the password and the timeout are those
// of CheckDirectory, and the early outcomes mean the same here.
//
// A nil error means the preview ran and Preview says how it ended;
// Preview.OK is the success, with Preview.Empty and no entry for a
// directory that is accessible and empty. A directory whose entries cannot
// be read is a failure, never an empty one. An error means the preview
// could not run or decide: the source or the path is invalid, a utility is
// missing, known_hosts cannot be read or written, or the context ended.
func PreviewDirectory(ctx context.Context, src Source, path string, consent *Consent) (Preview, error) {
	if ctx == nil {
		return Preview{}, errors.New("sshsource: nil context")
	}
	if err := ctx.Err(); err != nil {
		return Preview{}, err
	}
	if err := checkDirectoryPath(path); err != nil {
		return Preview{}, err
	}
	if _, _, err := normalize(src); err != nil {
		return Preview{}, err
	}
	opt := DefaultOptions()
	sys, err := hostSystem(opt)
	if err != nil {
		return Preview{}, fmt.Errorf("sshsource: %w", err)
	}
	return checkPreviewWith(ctx, src, path, consent, opt, sys)
}

// previewCommand is the connection of PreviewDirectory: the fixed script,
// which reads the path from the standard input, and no terminal on the
// server, as for CheckDirectory.
func previewCommand(path string) remoteCommand {
	return remoteCommand{command: previewScript, stdin: packDirectoryPath(path), noTTY: true}
}

// checkPreviewWith is checkWith for the preview: the path is refused before
// anything runs, then the same rules and the same early outcomes as in
// Check, with the fixed script in place of true.
func checkPreviewWith(ctx context.Context, src Source, path string, consent *Consent, opt Options, sys system) (Preview, error) {
	if err := checkDirectoryPath(path); err != nil {
		return Preview{}, err
	}
	var preview Preview
	result, err := checkWithCommand(ctx, src, consent, opt, sys, previewCommand(path), func(result Result, outcome utilityOutput) Result {
		preview = describePreview(result, outcome, src.Login, src.Password, removeCommand(result.Address, portOf(src.Port)))
		return preview.Result
	})
	if err != nil {
		return Preview{}, err
	}
	// The early outcomes, UnknownKey and ChangedKey, return before the
	// connection and the describe: they have the Result and no entry.
	preview.Result = result
	return preview, nil
}

func describePreview(result Result, outcome utilityOutput, login, password, remove string) Preview {
	switch outcome.Status {
	case dirOK, dirCannotRead:
		return describedListing(result, outcome, password)
	case dirNoPerl:
		result.Status = Failed
		result.Reason = withDetail("cannot list the directory on the source: perl is unavailable on the source",
			oneLine(redact(outcome.Stderr, password)))
		return Preview{Result: result}
	}
	return Preview{Result: describeDirectory(result, outcome, login, password, remove)}
}

func describedListing(result Result, outcome utilityOutput, password string) Preview {
	result.Status = Failed
	entries, err := parsePreview(outcome.Stdout)
	switch {
	case err != nil:
		result.Reason = withDetail("the source did not deliver the entries of the directory whole", err.Error())
		return Preview{Result: result}
	case outcome.Status == dirCannotRead:
		result.Reason = withDetail("cannot read the entries of the directory on the source: the login lacks the permission or the file system failed",
			oneLine(redact(outcome.Stderr, password)))
		return Preview{Result: result}
	}
	result.OK, result.Status = true, OK
	result.Empty = len(entries) == 0
	return Preview{Result: result, Entries: entries}
}

// parsePreview reads what previewScript writes: the entries as records of a
// type letter, a tab and the name, each ended by NUL. Nothing in a name is
// escaped or interpreted. A cut record, a type that is not known, the
// entries . and .., and more records than the bound are refused: the
// listing is taken whole or not at all. An empty listing is an empty one.
func parsePreview(out []byte) ([]Entry, error) {
	entries := []Entry{}
	for len(out) > 0 {
		if len(entries) == MaxPreviewEntries {
			return nil, fmt.Errorf("more than %d entries", MaxPreviewEntries)
		}
		end := bytes.IndexByte(out, 0)
		if end < 0 {
			return nil, errors.New("the last entry is cut")
		}
		record := out[:end]
		out = out[end+1:]
		if len(record) < 3 || record[1] != '\t' {
			return nil, errors.New("an entry is not a type, a tab and a name")
		}
		kind, ok := previewKind(record[0])
		if !ok {
			return nil, fmt.Errorf("an entry is of the unknown type %q", record[0])
		}
		name := string(record[2:])
		if name == "." || name == ".." {
			return nil, errors.New("an entry is . or ..")
		}
		entries = append(entries, Entry{Name: name, Kind: kind})
	}
	return entries, nil
}

// previewKind is the kind of a type letter, as find's %y gives it.
func previewKind(letter byte) (EntryKind, bool) {
	switch letter {
	case 'f':
		return EntryFile, true
	case 'd':
		return EntryDir, true
	case 'l':
		return EntryLink, true
	case 'c', 'b', 'p', 's', 'D', '?':
		return EntryOther, true
	}
	return "", false
}
