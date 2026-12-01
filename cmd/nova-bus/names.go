package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// nexus/<name> is the hook the Nexus server runs for one of its AIs: anyone
// sends to it, only the server acts as it (--nexus-server, serverGate). Redis
// keys keep the raw name; paths, labels and units take it encoded, so the '/'
// is never a folder. No plain name holds '~' or '\', and a Nexus name holds
// one '/', never first: both encodings are one to one and never . or ..
// ("--" would not be: nexus--alice is a plain name).
const nexusPrefix, maxNexusName = "nexus/", 128 // nova-sprint's row cap

// nexusName is nexus/<name>, <name> a plain name other than . and ..
func nexusName(n string) bool {
	rest, ok := strings.CutPrefix(n, nexusPrefix)
	return ok && validName(rest) && rest != "." && rest != ".." && len(n) <= maxNexusName
}

func validRecipient(n string) bool { return validName(n) || nexusName(n) }

// fileName is name in a path or a launchd label; unitName in a systemd unit
// name, which refuses '~' (\x2f is systemd-escape's own).
func fileName(name string) string { return strings.ReplaceAll(name, "/", "~") }
func unitName(name string) string { return strings.ReplaceAll(name, "/", `\x2f`) }

// asArg is name as a printed command's --as takes it.
func asArg(name string) string {
	if nexusName(name) {
		return name + " --nexus-server"
	}
	return name
}

// serverMarkPath, set at link time, is the mark (the functional tests); else
// it is ~/.config/nova-bus/nexus-server, ~ this uid's home in the user
// database (LookupId: unlike Current, a pure-Go build never falls back to
// $HOME, which any caller sets), "" when the uid is not found there.
var serverMarkPath = ""

func serverMark() string { return markOf(user.LookupId) }

func markOf(lookup func(uid string) (*user.User, error)) string {
	if serverMarkPath != "" {
		return serverMarkPath
	}
	u, err := lookup(strconv.Itoa(os.Getuid()))
	if err != nil || !filepath.IsAbs(u.HomeDir) {
		return ""
	}
	return filepath.Join(u.HomeDir, ".config", "nova-bus", "nexus-server")
}

// serverGate holds --nexus-server to a process that opens and reads the mark:
// a regular file of this user's, no symlink, mode 0600 or tighter, in a
// folder no one else writes. The server writes it and leaves it out of the
// sandbox wall of every AI it runs. The server and its AIs are one login, so
// this is the wall's line: a process outside every wall, or one that talks to
// Redis itself, is not held by it (README, Nexus names).
func serverGate(mark string, uid int) error {
	if mark == "" {
		return errors.New("this account's home is unknown, so there is no mark to read")
	}
	if err := ownDir(filepath.Dir(mark), uid, 0o022); err != nil {
		return fmt.Errorf("%s: %v", filepath.Dir(mark), err)
	}
	f, err := os.OpenFile(mark, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // ignored: a file only read
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	owner, _, ok := statOf(fi)
	switch {
	case !fi.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", mark)
	case fi.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s: mode %o is open to others: chmod 600 it", mark, fi.Mode().Perm())
	case !ok || int(owner) != uid:
		return fmt.Errorf("%s is not this user's", mark)
	}
	// A wall may allow the open and refuse the data: read a byte.
	if _, err := f.Read(make([]byte, 1)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
