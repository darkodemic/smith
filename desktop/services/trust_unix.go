//go:build unix

package services

import (
	"bufio"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/darkodemic/smith/internal/ops"
)

// trustedProgram refuses a program that somebody other than the person or
// the system could have put where it was found, or can change.
//
// The path is walked from the root, one name at a time, and every link on
// the way is followed by hand, so that everything the path passes through
// is looked at: each directory, each link, the directories a link leads
// through, and the file at the end. A link in the middle of a chain that
// sits in a directory others can write to is theirs to point elsewhere
// between this check and the start, however private the two ends are.
//
// Each of them has to be owned by the person or by root. Nobody else may
// be able to write to a directory or to the file:
//
//   - not everybody and not a group, except in a directory that keeps each
//     user's entries their own (the sticky bit, as on /tmp and on the
//     store of a package manager) and that is not the one that holds the
//     program itself;
//   - a group may write where it holds nobody but the person and root
//     (groupOnlyMine).
//
// A `smith` in a shared temporary directory is another user's to plant,
// and one in a directory a group shares is that group's to replace.
func trustedProgram(program string) error {
	if !filepath.IsAbs(program) {
		return ops.Newf(ops.CategoryPrecondition, "%s is no full path of a program; it is not started", program)
	}
	me := os.Getuid()
	refuse := func(p string) error {
		return ops.Newf(ops.CategoryPrecondition, "%s was found, but %s can be changed by other users of this device; it is not started", program, p).
			WithRemediation("install the program where only you or the system can write")
	}
	type entry struct {
		path string
		info os.FileInfo
	}
	root, err := os.Lstat("/")
	if err != nil {
		return err
	}
	passed := []entry{{"/", root}}
	// Neither the path nor a link's target is tidied as text: "x/.." is
	// the directory above what x leads to, which is not where x stands
	// when x is a link.
	rest := strings.Split(program, "/")
	cur := "/"
	for hops := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		info, err := os.Lstat(next)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			passed = append(passed, entry{next, info})
			cur = next
			continue
		}
		// A link: its owner made it, and the directory that holds it,
		// which was passed, says who can replace it.
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != 0 && int(st.Uid) != me {
			return refuse(next)
		}
		if hops++; hops > 40 {
			return ops.Newf(ops.CategoryPrecondition, "%s leads through too many links; it is not started", program)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return err
		}
		if filepath.IsAbs(target) {
			cur = "/"
		}
		rest = append(strings.Split(target, "/"), rest...)
	}
	last := passed[len(passed)-1]
	if !last.info.Mode().IsRegular() {
		return ops.Newf(ops.CategoryPrecondition, "%s is no program file; it is not started", program)
	}
	holds := filepath.Dir(last.path)
	groups := map[int]bool{}
	for _, e := range passed {
		st, ok := e.info.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		owner, mode := int(st.Uid), e.info.Mode()
		if owner != 0 && owner != me {
			return refuse(e.path)
		}
		// A directory further up that keeps entries their owners' (the
		// sticky bit) may be written to by others: they can add to it,
		// not replace what is there. That holds for everybody (/tmp) and
		// for a group (the store of a package manager).
		kept := mode.IsDir() && mode&os.ModeSticky != 0 && e.path != holds
		if mode.Perm()&0o002 != 0 && !kept {
			return refuse(e.path)
		}
		if mode.Perm()&0o020 != 0 && !kept {
			gid := int(st.Gid)
			only, known := groups[gid]
			if !known {
				only = groupOnlyMine(gid, me)
				groups[gid] = only
			}
			if !only {
				return refuse(e.path)
			}
		}
	}
	return nil
}

// groupOnlyMine reports whether a group holds nobody but the person and
// root, as far as the device's own files say: its members in /etc/group,
// and the users of /etc/passwd whose own group it is. Where the files do
// not say (a group they do not list, a system that keeps its groups in a
// directory service, as macOS does), it is not: what a group can write is
// then taken as writable by others.
func groupOnlyMine(gid, me int) bool {
	if runtime.GOOS == "darwin" {
		return false
	}
	return groupOnly("/etc/passwd", "/etc/group", gid, me)
}

// groupOnly is groupOnlyMine over the two files it is handed. Users a
// directory service knows and these files do not are not seen.
func groupOnly(passwd, group string, gid, me int) bool {
	names := map[string]int{}
	listed := false
	if !eachLine(passwd, func(f []string) {
		if len(f) < 4 {
			return
		}
		uid, err1 := strconv.Atoi(f[2])
		primary, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			return
		}
		names[f[0]] = uid
		if primary == gid && uid != 0 && uid != me {
			listed = true
		}
	}) || listed {
		return false
	}
	found, others := false, false
	if !eachLine(group, func(f []string) {
		if len(f) < 4 {
			return
		}
		if g, err := strconv.Atoi(f[2]); err != nil || g != gid {
			return
		}
		found = true
		for _, member := range strings.Split(f[3], ",") {
			if member = strings.TrimSpace(member); member == "" {
				continue
			}
			if uid, ok := names[member]; !ok || (uid != 0 && uid != me) {
				others = true
			}
		}
	}) {
		return false
	}
	return found && !others
}

// eachLine reads a colon-separated file of the system, a line at a time.
func eachLine(path string, fn func(fields []string)) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fn(strings.Split(line, ":"))
	}
	return sc.Err() == nil
}
