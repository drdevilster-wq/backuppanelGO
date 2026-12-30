package sshsource

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/drdevilster-wq/backuppanelGO/internal/usage"
)

// Stream directories on the source. Neither filenames nor file contents
// cross the connection. Abort instead of reporting a partial total.
const sizeScript = directoryPrelude + `exec perl -T -e '
 use strict;
 use warnings;
 my $pulse=time;
 my ($bytes,$files,$dirs)=(0,0,0);
 sub walk {
   my ($path)=@_;
   opendir(my $dh,$path) or die "open";
   while (1) {
     $!=0;
     my $name=readdir($dh);
     if (!defined $name) { die "read" if $!; last; }
     next if $name eq "." || $name eq "..";
     # Let a disconnected SSH channel interrupt a long walk.
     if (time-$pulse>=5) {syswrite(STDERR,".") or die "disconnect"; $pulse=time;}
     my $child="$path/$name";
     my @stat=lstat($child);
     die "stat" unless @stat;
     if (-d _) { ++$dirs; walk($child); }
     elsif (-f _) { ++$files; $bytes+=$stat[7]; }
   }
   closedir($dh) or die "close";
 }
 walk(".");
 print "$bytes $files $dirs\n" or die "write";
 close(STDOUT) or die "flush";
'`

func parseTotals(raw []byte) (usage.Totals, error) {
	var n [3]uint64
	fields := strings.Split(strings.TrimSuffix(string(raw), "\n"), " ")
	invalid := errors.New("invalid size response")
	if len(fields) != 3 || !strings.HasSuffix(string(raw), "\n") {
		return usage.Totals{}, invalid
	}
	for i, s := range fields {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return usage.Totals{}, invalid
		}
		n[i] = v
	}
	return usage.Totals{Bytes: n[0], Files: n[1], Directories: n[2]}, nil
}

func Measure(ctx context.Context, src Source, path string) (usage.Totals, error) {
	if err := ValidateDirectory(src, path); err != nil {
		return usage.Totals{}, err
	}
	opt := DefaultOptions()
	sys, err := hostSystem(opt)
	if err != nil {
		return usage.Totals{}, err
	}
	var total usage.Totals
	cmd := remoteCommand{command: sizeScript, stdin: packDirectoryPath(path), noTTY: true, longRunning: true}
	result, err := checkWithCommand(ctx, src, nil, opt, sys, cmd, func(r Result, out utilityOutput) Result {
		if out.Status == 0 {
			var parseErr error
			total, parseErr = parseTotals(out.Stdout)
			r.OK = parseErr == nil
		}
		return r
	})
	if err != nil {
		return usage.Totals{}, err
	}
	if !result.OK {
		if result.Status == UnknownKey || result.Status == ChangedKey {
			return usage.Totals{}, usage.ErrKey
		}
		return usage.Totals{}, usage.ErrRead
	}
	return total, nil
}
