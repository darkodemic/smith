package sandbox

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/credpaths"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/transfers"
	"github.com/darkodemic/smith/internal/version"
)

// ExportVersion is the archive format version.
const ExportVersion = 1

// ManifestName is the manifest entry inside an export archive.
const ManifestName = "smith-export.json"

// MaxExportFileBytes bounds one exported file.
const MaxExportFileBytes = 512 << 20

// ExportManifest describes an exported sandbox. It names profiles and
// revisions as information only: credentials, grants and host policy never
// travel with an export, and the new host approves them again.
type ExportManifest struct {
	Version     int               `json:"version"`
	SmithVerion string            `json:"smith_version"`
	ExportedAt  time.Time         `json:"exported_at"`
	Sandbox     ExportedSandbox   `json:"sandbox"`
	Volumes     []ExportedVolume  `json:"volumes"`
	Excluded    []string          `json:"excluded"`
	Notes       []string          `json:"notes"`
	Versions    map[string]string `json:"versions,omitempty"`
}

// ExportedSandbox is the non-secret description of the sandbox.
type ExportedSandbox struct {
	Name            string `json:"name"`
	Project         string `json:"project,omitempty"`
	Profile         string `json:"profile"`
	Network         string `json:"network"`
	ImageRef        string `json:"image_ref"`
	ImageDigest     string `json:"image_digest,omitempty"`
	Adapter         string `json:"adapter"`
	NativeSessionID string `json:"native_session_id,omitempty"`
	NativeSource    string `json:"native_source,omitempty"`
	// ConversationPendingSince is the launch time of a conversation the
	// agent may have recorded in the home after Smith last looked (a
	// runtime that died, T-0034); the import's first start collects it.
	ConversationPendingSince string          `json:"conversation_pending_since,omitempty"`
	Policy                   json.RawMessage `json:"policy"`
	AuthProfile              string          `json:"auth_profile_hint,omitempty"`
	// ConfigProfile and ConfigRevision are written by hosts from the ACP-1.0
	// days; they are read for the import warning only.
	ConfigProfile  string `json:"config_profile_hint,omitempty"`
	ConfigRevision string `json:"config_revision_hint,omitempty"`
	// Setup and SetupRevision name the agent setup of the source sandbox
	// (ADR-0025) as information; the content travels with the setup, not
	// with the archive.
	Setup         string `json:"setup_hint,omitempty"`
	SetupRevision string `json:"setup_revision_hint,omitempty"`
}

// ExportedVolume records one archived volume and its content digest.
type ExportedVolume struct {
	Role      string `json:"role"`
	MountPath string `json:"mount_path"`
	Entry     string `json:"entry"`
	Files     int    `json:"files"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
}

// ExportOptions tune an export.
type ExportOptions struct {
	// IncludeCache also archives the cache volume when the sandbox has one.
	IncludeCache bool
}

// Export writes a portable archive of a stopped sandbox to w. The runtime
// must be stopped so that nothing writes while the volumes are read.
func (s *Service) Export(ctx context.Context, oc OpContext, name string, w io.Writer, opts ExportOptions) (*ExportManifest, error) {
	sess, err := s.sandboxByName(ctx, name)
	if err != nil {
		return nil, err
	}
	// Under the sandbox lock and in the journal like every other operation:
	// a start in another terminal must wait, or the archive would read the
	// volumes while the runtime boots and the clone writes.
	var manifest ExportManifest
	err = s.run(ctx, oc, "export", sess.ID, map[string]any{"name": name, "include_cache": opts.IncludeCache}, &manifest, func(ctx context.Context, op *store.Operation) (any, error) {
		sess, err := s.store.GetSandbox(ctx, sess.ID)
		if err != nil {
			return nil, err
		}
		return s.exportLocked(ctx, sess, w, opts)
	})
	if err != nil {
		return nil, err
	}
	return &manifest, nil
}

// exportLocked writes the archive for a sandbox the caller already resolved.
// Callers that hold the sandbox lock use it directly so that an export taken
// as part of a larger operation cannot race with that operation.
func (s *Service) exportLocked(ctx context.Context, sess *store.Sandbox, w io.Writer, opts ExportOptions) (*ExportManifest, error) {
	name := sess.Name
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeStopped {
		return nil, ops.Newf(ops.CategoryConflict, "the runtime is %s; an export needs a stopped runtime so that nothing writes while it is read", sess.ObservedRuntimeState).
			WithRemediation("run `smith stop " + name + "` and export again")
	}
	archiver, ok := s.backend.(backend.VolumeArchiver)
	if !ok {
		return nil, ops.New(ops.CategoryUnsupported, "this backend cannot archive sandbox volumes")
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return nil, err
	}
	ab, err := s.store.GetAgentBinding(ctx, sess.ID)
	if err != nil {
		return nil, err
	}
	manifest := &ExportManifest{Version: ExportVersion, SmithVerion: version.Version, ExportedAt: s.now().UTC(),
		Versions: map[string]string{"image": sess.ImageRef, "image_digest": sess.ImageDigest},
		Sandbox: ExportedSandbox{Name: sess.Name, Project: sess.Project, Profile: sess.Profile, Network: sess.Network,
			ImageRef: sess.ImageRef, ImageDigest: sess.ImageDigest, Adapter: ab.Adapter, NativeSessionID: ab.NativeSessionID,
			NativeSource: ab.NativeSource, ConversationPendingSince: RecordedPendingConversation(ab).Since, Policy: sess.Policy}}
	if ai, err := s.authInfo(ctx, sess); err == nil && ai != nil {
		manifest.Sandbox.AuthProfile = ai.ProfileAlias
	}
	if si, err := s.setupInfo(ctx, sess); err == nil && si != nil {
		manifest.Sandbox.Setup, manifest.Sandbox.SetupRevision = si.Setup, si.Applied
	}
	excluded := s.exportExclusions(ab.Adapter, policy)
	manifest.Excluded = excluded.describe()
	manifest.Notes = []string{
		"Credentials, auth profiles, project grants and host policy are not part of this archive; the new host approves them again.",
		"Vendor authentication files of the agent are excluded by path; an instruction or transcript may still hold text the operator pasted there.",
		"Importing creates a new sandbox with new identifiers, new volumes and no SSH grants.",
	}
	spec := offlineSpec(sess, policy)
	tw := tar.NewWriter(w)
	volumes := []struct{ role, mount string }{{"workspace", policy.Workspace}, {"home", policy.Home}}
	if opts.IncludeCache && sess.CacheVolume != "" {
		volumes = append(volumes, struct{ role, mount string }{"cache", "/cache"})
	}
	for _, v := range volumes {
		entry := "volumes/" + v.role + ".tar"
		rec, err := s.archiveVolume(ctx, archiver, spec, v.mount, entry, tw, excluded)
		if err != nil {
			return nil, err
		}
		rec.Role, rec.MountPath = v.role, v.mount
		manifest.Volumes = append(manifest.Volumes, *rec)
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "export manifest is not serializable")
	}
	if len(data) > maxManifestBytes {
		return nil, ops.Newf(ops.CategoryInternal, "the export manifest is %d bytes, above the %d an import reads", len(data), maxManifestBytes)
	}
	if err := writeTarEntry(tw, ManifestName, data); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, wrapWrite(ops.CategoryBackend, err, "export archive could not be finished")
	}
	return manifest, nil
}

// exclusion is a set of paths, relative to a volume mount, that never leave
// the host in an export.
type exclusion struct {
	// home holds home-relative paths.
	home map[string]bool
	// homePrefix holds home-relative directory prefixes.
	homePrefix []string
	// base holds file names excluded wherever they appear.
	base    map[string]bool
	reasons map[string]string
}

func (e exclusion) describe() []string {
	out := make([]string, 0, len(e.reasons))
	for p, why := range e.reasons {
		out = append(out, p+" ("+why+")")
	}
	sort.Strings(out)
	return out
}

// skip reports whether a volume-relative path is excluded, by exact path,
// by directory prefix or by a credential-shaped file name anywhere in the
// tree. The name rule is deliberately broad: a stray credential file is
// worse than an export that misses one convenience file.
func (e exclusion) skip(role, rel string) bool {
	if e.base[path.Base(rel)] {
		return true
	}
	if role != "home" {
		return false
	}
	if e.home[rel] {
		return true
	}
	for _, prefix := range e.homePrefix {
		if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
			return true
		}
	}
	return false
}

// exportExclusions lists what an export leaves behind: the adapter's own
// authentication paths, the sandbox's trust and account state, and anything
// Smith stages at runtime.
func (s *Service) exportExclusions(_ string, policy Policy) exclusion {
	ex := exclusion{home: map[string]bool{}, base: map[string]bool{}, reasons: map[string]string{}}
	add := func(rel, why string) {
		ex.home[rel] = true
		ex.reasons[rel] = why
	}
	// Every registered adapter's authentication paths, not only the one this
	// sandbox uses: a home may hold another adapter's leftovers.
	spec := agent.Spec{Home: policy.Home, Workspace: policy.Workspace}
	for _, ad := range s.adapters {
		for _, p := range ad.DescribeAuth(spec).Paths {
			if rel, ok := relUnder(policy.Home, p); ok {
				add(rel, "vendor authentication")
			}
		}
	}
	// The one list every boundary uses (credpaths): what the collector
	// refuses from the operator's home and what a folder upload keeps
	// local is also what an export leaves in the sandbox.
	for _, rel := range credpaths.UnderHome {
		add(rel, "credentials, keys or history")
		ex.homePrefix = append(ex.homePrefix, rel)
	}
	add(".docker/config.json", "credentials or keys")
	for _, name := range credpaths.Basenames {
		ex.base[name] = true
		ex.reasons["**/"+name] = "credential file name"
	}
	return ex
}

func relUnder(root, p string) (string, bool) {
	if !strings.HasPrefix(p, root+"/") {
		return "", false
	}
	return strings.TrimPrefix(p, root+"/"), true
}

// archiveVolume copies one volume into the export as a nested tar entry,
// dropping excluded paths and anything that is not a regular file or
// directory. Symbolic links, hard links, devices and sockets are never
// exported: restoring them elsewhere would be unsafe.
func (s *Service) archiveVolume(ctx context.Context, archiver backend.VolumeArchiver, spec backend.SandboxSpec, mount, entry string, out *tar.Writer, ex exclusion) (*ExportedVolume, error) {
	role := strings.TrimSuffix(path.Base(entry), ".tar")
	stream, err := archiver.ArchiveVolume(ctx, spec, mount)
	if err != nil {
		return nil, ops.Coerce(err)
	}
	defer func() { _ = stream.Close() }()
	// The inner archive is spooled to a temporary file, never held in
	// memory: a workspace of several gigabytes would otherwise cost the
	// daemon two to three times its size in RAM (the upgrade backup takes
	// this path without the control channel's size limit in front of it).
	// It sits in the transfers directory, on the disk of the state
	// directory: the system's temporary directory may be a tmpfs, which is
	// memory again.
	dir, err := s.spoolDir()
	if err != nil {
		return nil, err
	}
	if err := transfers.Room(dir, 0); err != nil {
		return nil, err
	}
	spool, err := os.CreateTemp(dir, transfers.ExportSpoolPrefix+"*")
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "export spool file cannot be created")
	}
	defer func() {
		_ = spool.Close()
		_ = os.Remove(spool.Name())
	}()
	inner := tar.NewWriter(&transfers.RoomWriter{W: spool, Dir: dir, Every: transfers.CheckEvery})
	tr := tar.NewReader(stream)
	base := path.Base(mount)
	rec := &ExportedVolume{Entry: entry}
	hash := sha256.New()
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ops.Wrap(ops.CategoryBackend, err, "reading the "+role+" volume")
		}
		// Every name sits under the base name of the mount; one that does
		// not is a backend that names them otherwise, and guessing would
		// rename the volume's files.
		rest, ok := strings.CutPrefix(hdr.Name, base)
		if !ok || rest != "" && !strings.HasPrefix(rest, "/") {
			return nil, ops.Newf(ops.CategoryBackend, "the %s volume archive holds %q, which is not under %s/", role, hdr.Name, base)
		}
		// The backends name a directory with a trailing slash; the archive
		// gets one slash, written below.
		rel := strings.TrimRight(strings.TrimPrefix(rest, "/"), "/")
		if rel == "" {
			continue
		}
		if ex.skip(role, rel) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := inner.WriteHeader(&tar.Header{Name: rel + "/", Mode: hdr.Mode, Typeflag: tar.TypeDir, ModTime: hdr.ModTime}); err != nil {
				return nil, err
			}
		case tar.TypeReg:
			if hdr.Size > MaxExportFileBytes {
				return nil, ops.Newf(ops.CategoryInvalidInput, "%q is %d bytes, above the export limit", rel, hdr.Size)
			}
			if err := inner.WriteHeader(&tar.Header{Name: rel, Mode: hdr.Mode, Size: hdr.Size, Typeflag: tar.TypeReg, ModTime: hdr.ModTime}); err != nil {
				return nil, err
			}
			hash.Write([]byte(rel))
			// One pass: the bytes go to the spool and into the digest as
			// they arrive, and the archive reader enforces the declared
			// size, so a short or long entry is an error, not a corrupt
			// archive.
			n, err := io.Copy(io.MultiWriter(inner, hash), tr) //nolint:gosec // G110: the read is bounded by a size limit checked above
			if err != nil {
				return nil, wrapWrite(ops.CategoryBackend, err, "reading "+rel)
			}
			if n != hdr.Size {
				return nil, ops.Newf(ops.CategoryBackend, "%s: the volume archive declared %d bytes and delivered %d", rel, hdr.Size, n)
			}
			rec.Files++
			rec.Bytes += n
		case tar.TypeSymlink:
			// A relative link that stays inside the volume (node_modules/.bin
			// and the like) is part of the workspace and travels; an absolute
			// one, or one that climbs out of the volume, would point at the
			// importing host's files and is dropped.
			if !SafeVolumeLink(rel, hdr.Linkname) {
				continue
			}
			if err := inner.WriteHeader(&tar.Header{Name: rel, Mode: hdr.Mode, Typeflag: tar.TypeSymlink, Linkname: hdr.Linkname, ModTime: hdr.ModTime}); err != nil {
				return nil, err
			}
			hash.Write([]byte(rel))
			hash.Write([]byte("->" + hdr.Linkname))
		default:
			// Devices, sockets, fifos and hard links are dropped on purpose.
			continue
		}
	}
	if err := inner.Close(); err != nil {
		return nil, err
	}
	rec.SHA256 = "sha256:" + hex.EncodeToString(hash.Sum(nil))
	size, err := spool.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "export spool file cannot be measured")
	}
	if _, err := spool.Seek(0, io.SeekStart); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "export spool file cannot be rewound")
	}
	if err := out.WriteHeader(&tar.Header{Name: entry, Mode: 0o600, Size: size, Typeflag: tar.TypeReg}); err != nil {
		return nil, wrapWrite(ops.CategoryInternal, err, "writing "+entry)
	}
	if _, err := io.Copy(out, spool); err != nil {
		return nil, wrapWrite(ops.CategoryInternal, err, "writing "+entry)
	}
	return rec, nil
}

func writeTarEntry(w *tar.Writer, name string, data []byte) error {
	if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		return wrapWrite(ops.CategoryInternal, err, "writing "+name)
	}
	if _, err := w.Write(data); err != nil {
		return wrapWrite(ops.CategoryInternal, err, "writing "+name)
	}
	return nil
}

// offlineSpec is the minimal sandbox spec the offline volume helper of export
// and import needs: the image and the sandbox volumes. A stopped sandbox has
// no run.
func offlineSpec(sess *store.Sandbox, policy Policy) backend.SandboxSpec {
	workspace, home := sandboxVolumes(sess)
	image := sess.ImageDigest
	if image == "" {
		image = sess.ImageRef
	}
	spec := backend.SandboxSpec{SandboxID: sess.ID, Name: sess.Name, Image: image, Profile: policy.Profile, User: policy.User,
		Workspace: policy.Workspace, Home: policy.Home,
		Volumes: []backend.VolumeSpec{{Name: workspace, MountPath: policy.Workspace}, {Name: home, MountPath: policy.Home}}}
	if sess.CacheVolume != "" {
		spec.Volumes = append(spec.Volumes, backend.VolumeSpec{Name: sess.CacheVolume, MountPath: "/cache"})
	}
	return spec
}

// wrapWrite wraps an error of writing the archive, unless it already is one
// of Smith's: the writer of a download or of the result refuses at its limit
// or when the disk runs short, and that refusal, with its remediation, is
// what the caller should see.
func wrapWrite(category ops.Category, err error, message string) error {
	var e *ops.Error
	if errors.As(err, &e) {
		return e
	}
	return ops.Wrap(category, err, message)
}
