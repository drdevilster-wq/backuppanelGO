package smbsource

import (
	"fmt"
	"os"
	"strings"
	"unicode"
)

// mountCIFSArgs is the command of mount.cifs: the service, the mount
// point, no update of the mount tables of user space, and the options.
// The login and the password are not among them: the credentials file is.
// There is no shell, and every value is one argument.
func mountCIFSArgs(unc, point, credentials string) []string {
	return []string{unc, point, "-n", "-o", mountOptions(credentials)}
}

// mountOptions is the one -o argument: the fixed port, the dialect, the
// flags, a socket of its own, and the credentials file.
func mountOptions(credentials string) string {
	return fmt.Sprintf("port=%d,%s,%s,%s,credentials=%s", Port, Version, MountFlags, NoShareSocket, credentials)
}

// helperEnvironment is all mount.cifs gets: neither USER, which it would
// take for a missing username, nor PASSWD and PASSWD2, which it would take
// for a missing password, nor anything else of the service's environment;
// and the C locale, so that what it writes is what the panel reads.
func helperEnvironment() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
}

// credentials is the content of the credentials file: the login and the
// password, each on one line of its own, and no domain.
func credentials(src Source) []byte {
	return []byte("username=" + src.Login + "\npassword=" + src.Password + "\n")
}

// describe turns how mount.cifs ended into the kind and the reason of the
// failure. What it wrote is a diagnosis: one line, bounded, with the
// password removed should the utility ever echo it.
func describe(out utilityOutput, password string) (Kind, string) {
	detail := oneLine(redact(out.Stdout+" "+out.Stderr, password))
	text := strings.ToLower(out.Stdout + "\n" + out.Stderr)
	says := func(words ...string) bool {
		for _, word := range words {
			if strings.Contains(text, word) {
				return true
			}
		}
		return false
	}
	switch {
	case out.Status < 0:
		return KindUtility, "mount.cifs was terminated by a signal"
	case says("only root", "not root", "operation not permitted"):
		return KindHost, withDetail("the service user is not allowed to mount: mount.cifs must be run by root", detail)
	case says("permission denied", "logon failure", "access denied", "authentication failed",
		"no match for that account", "bad username or password", "user name or password"):
		return KindAuthorization, withDetail("the server did not accept the login, the password or the share", detail)
	case says("no such file or directory", "no such file or share"):
		return KindNotFound, withDetail("the server has no share of that name", detail)
	case says("host is down", "no route to host", "network is unreachable", "connection timed out",
		"connection refused", "connection reset", "timed out waiting for response",
		"mount error(115): could not connect to", "operation now in progress", "transport endpoint is not connected"):
		return KindUnreachable, withDetail("the server cannot be reached on port 445", detail)
	case says("function not implemented"):
		return KindVersion, withDetail("the server does not speak SMB 3.0 or later", detail)
	case says("no such device\n", "cifs filesystem not registered"):
		return KindHost, withDetail("the kernel has no CIFS filesystem: the cifs module is missing", detail)
	default:
		return KindUtility, withDetail(fmt.Sprintf("mount.cifs ended with status %d", out.Status), detail)
	}
}

// oneLine makes a diagnosis out of what a utility wrote: one line of
// printable text, bounded. The output of a server is not a log.
func oneLine(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, text)
	if runes := []rune(text); len(runes) > reasonDetailLen {
		text = string(runes[:reasonDetailLen]) + "..."
	}
	return text
}

// redact removes the password from a diagnosis, should a utility ever echo
// it.
func redact(text, password string) string {
	if password != "" {
		text = strings.ReplaceAll(text, password, "***")
	}
	return text
}

func withDetail(text, detail string) string {
	if detail == "" {
		return text
	}
	return text + ": " + detail
}
