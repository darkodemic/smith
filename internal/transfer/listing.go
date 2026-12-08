package transfer

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Kind classifies a remote directory entry from its mode string.
type Kind string

// Entry kinds. Anything that is not a regular file or a directory is refused
// by both directions of a transfer.
const (
	KindFile    Kind = "file"
	KindDir     Kind = "directory"
	KindSymlink Kind = "symbolic link"
	KindOther   Kind = "special file"
)

// Entry is one line of a long listing.
type Entry struct {
	Name string
	Kind Kind
	Size int64
	Mode string
}

// Listing is the parsed result of one `ls -lan DIR` command. Missing is true
// when the command produced no entries at all, which is how a directory that
// does not exist (or cannot be read) looks in batch output: the error goes
// to stderr and the `-` prefix keeps the batch going.
type Listing struct {
	Dir     string
	Entries map[string]Entry
}

// Lookup returns the entry with the given base name.
func (l Listing) Lookup(name string) (Entry, bool) {
	e, ok := l.Entries[name]
	return e, ok
}

// Exists reports whether the listing holds any entry. A readable directory
// always lists at least `.` and `..`, which are counted here although they
// are not kept as entries.
func (l Listing) Exists() bool { return l.Dir != "" && l.Entries != nil }

// echoRE matches the echo sftp prints for each batch command; the leading
// `-` is echoed too.
var echoRE = regexp.MustCompile(`^sftp> -?ls -lan (".*")$`)

// entryRE matches one line of `ls -lan`: mode (10 chars plus a trailing
// ACL slot), link count (sftp prints `?`), numeric owner and group, size,
// month, day, either `HH:MM` or a year, one space, then the name. The name
// is taken verbatim to the end of the line.
var entryRE = regexp.MustCompile(`^(\S{10})\s+\S+\s+\S+\s+\S+\s+(\d+)\s+\S+\s+\d{1,2}\s+(?:\d{1,2}:\d{2}|\d{4}) (.*)$`)

// ParseListings reads the stdout of a batch made of Ls commands and returns
// one Listing per listed directory, keyed by the directory path as it was
// quoted in the script. Names arrive prefixed with the listed directory and,
// because the client runs in the C locale, with non-ASCII bytes written as
// octal escapes; both are undone here.
func ParseListings(stdout string) map[string]Listing {
	out := map[string]Listing{}
	var cur *Listing
	for _, raw := range strings.Split(stdout, "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "sftp> ") {
			cur = nil
			if m := echoRE.FindStringSubmatch(line); m != nil {
				if dir, ok := Unquote(m[1]); ok {
					l := Listing{Dir: dir}
					out[dir] = l
					cur = &l
				}
			}
			continue
		}
		if cur == nil {
			continue
		}
		m := entryRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := decodeOctal(m[3])
		name = stripDir(name, cur.Dir)
		if cur.Entries == nil {
			cur.Entries = map[string]Entry{}
			out[cur.Dir] = *cur
		}
		if name == "." || name == ".." || name == "" || strings.Contains(name, "/") {
			continue
		}
		size, _ := strconv.ParseInt(m[2], 10, 64)
		cur.Entries[name] = Entry{Name: name, Kind: kindOf(m[1]), Size: size, Mode: m[1]}
	}
	return out
}

// kindOf reads the file type from the first character of a mode string.
func kindOf(mode string) Kind {
	switch mode[0] {
	case '-':
		return KindFile
	case 'd':
		return KindDir
	case 'l':
		return KindSymlink
	default:
		return KindOther
	}
}

// stripDir removes the listed directory from a name sftp printed as a full
// path. A name that does not start with the directory is returned as is.
func stripDir(name, dir string) string {
	prefix := dir
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	if strings.HasPrefix(name, prefix) {
		return name[len(prefix):]
	}
	if path.Dir(name) == path.Clean(dir) {
		return path.Base(name)
	}
	return name
}

// decodeOctal turns the `\ooo` escapes of sftp's C-locale output back into
// bytes. A backslash not followed by three octal digits is kept literally.
func decodeOctal(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			v, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
			if err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }
