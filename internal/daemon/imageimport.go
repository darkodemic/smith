package daemon

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/control"
	"github.com/darkodemic/smith/internal/controlapi"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/vmimage"
)

// Image uploads (ADR-0013). A `docker save` archive is gigabytes, and the
// control protocol is JSON lines bounded by control.MaxLineBytes, so the
// client sends it in sequential chunks. The daemon spools them into a file
// under its own state directory, verifies size and SHA-256 against what the
// client announced, and only then hands the archive to the backend. Nothing
// about this needs network access or a shell for the runtime account.
const (
	// maxImageUploadBytes bounds one archive; a runtime image is well under it.
	maxImageUploadBytes = 16 << 30
	// maxImageUploads bounds the uploads in flight at once, and
	// maxImageUploadTotalBytes what they may announce together: a scripted
	// `smith image import` must not fill the state directory.
	maxImageUploads          = 2
	maxImageUploadTotalBytes = 32 << 30
	// imageUploadMaxAge drops an upload nobody touched for this long.
	imageUploadMaxAge = time.Hour
)

type imageUploads struct {
	mu    sync.Mutex
	dir   string
	items map[string]*imageUpload
	now   func() time.Time
	// vmStore receives guest image bundles (controlapi.ImageKindVM); nil
	// refuses them at begin.
	vmStore *vmimage.Store
}

type imageUpload struct {
	id        string
	principal string
	path      string
	f         *os.File
	size      int64
	got       int64
	want      string
	h         hash.Hash
	touched   time.Time
	// kind is "" for a `docker save` archive, controlapi.ImageKindVM for a
	// guest image bundle.
	kind string
}

func newImageUploads(dir string) *imageUploads {
	u := &imageUploads{dir: dir, items: map[string]*imageUpload{}, now: time.Now}
	u.sweep()
	return u
}

// sweep removes spool files a previous daemon left behind (it was killed or
// rebooted mid upload). Nothing in the directory belongs to a live upload
// when the daemon starts.
func (u *imageUploads) sweep() {
	entries, err := os.ReadDir(u.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), "image-") && strings.HasSuffix(e.Name(), ".tar") {
			_ = os.Remove(filepath.Join(u.dir, e.Name()))
		}
	}
}

// canLoad reports whether the backend can take an archive at all, so that a
// caller learns it at begin, not after gigabytes.
func canLoad(be backend.Backend) bool {
	_, ok := be.(backend.ImageLoader)
	return ok
}

// uploadPrincipal identifies the caller for the lifetime of an upload. The
// pid is left out on purpose: every step of one import comes from the same
// client process, but nothing else about the protocol promises that.
func uploadPrincipal(call *control.Call) string {
	return fmt.Sprintf("%s:uid=%d", call.Principal.Role, call.Principal.UID)
}

// begin opens an upload of a `docker save` archive after validating what
// the client announced.
func (u *imageUploads) begin(principal string, size int64, sha string, be backend.Backend) (string, error) {
	if !canLoad(be) {
		return "", ops.New(ops.CategoryUnsupported, "this backend cannot load image archives")
	}
	return u.open(principal, size, sha, "")
}

// beginVM opens an upload of a guest image bundle (ADR-0037 D2).
func (u *imageUploads) beginVM(principal string, size int64, sha string) (string, error) {
	if u.vmStore == nil {
		return "", ops.New(ops.CategoryUnsupported, "this smithd has no guest image store")
	}
	return u.open(principal, size, sha, controlapi.ImageKindVM)
}

func (u *imageUploads) open(principal string, size int64, sha, kind string) (string, error) {
	switch {
	case size <= 0:
		return "", ops.New(ops.CategoryInvalidInput, "image archive size must be positive")
	case size > maxImageUploadBytes:
		return "", ops.Newf(ops.CategoryInvalidInput, "image archive of %d bytes exceeds the %d byte limit", size, maxImageUploadBytes)
	case len(sha) != 64 || strings.Trim(strings.ToLower(sha), "0123456789abcdef") != "":
		return "", ops.New(ops.CategoryInvalidInput, "image archive sha256 must be 64 hex characters")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.expireLocked()
	if len(u.items) >= maxImageUploads {
		return "", ops.Newf(ops.CategoryConflict, "%d image uploads are already in flight", len(u.items)).
			WithRemediation("let them finish or expire (an untouched upload is dropped after an hour), then retry")
	}
	var announced int64
	for _, up := range u.items {
		announced += up.size
	}
	if announced+size > maxImageUploadTotalBytes {
		return "", ops.Newf(ops.CategoryPrecondition, "the uploads in flight announce %d bytes together with this one, above the %d byte limit", announced+size, maxImageUploadTotalBytes).
			WithRemediation("let the running upload finish, then retry")
	}
	if err := os.MkdirAll(u.dir, 0o700); err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "upload directory "+u.dir+" cannot be created")
	}
	f, err := os.CreateTemp(u.dir, "image-*.tar")
	if err != nil {
		return "", ops.Wrap(ops.CategoryInternal, err, "upload file cannot be created")
	}
	up := &imageUpload{id: uuid.NewString(), principal: principal, path: f.Name(), f: f, size: size,
		want: strings.ToLower(sha), h: sha256.New(), touched: u.now(), kind: kind}
	u.items[up.id] = up
	return up.id, nil
}

// chunk appends the next sequential piece. Offsets must match what the
// daemon holds, so a retried or reordered chunk is refused rather than
// silently corrupting the archive.
func (u *imageUploads) chunk(principal, id string, offset int64, data []byte) (int64, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.expireLocked()
	up, err := u.lookupLocked(principal, id)
	if err != nil {
		return 0, err
	}
	if len(data) == 0 {
		return up.got, ops.New(ops.CategoryInvalidInput, "empty chunk")
	}
	if offset != up.got {
		return up.got, ops.Newf(ops.CategoryConflict, "chunk offset %d does not match the %d bytes received so far", offset, up.got).
			WithRemediation("resend from the offset the daemon reports")
	}
	if up.got+int64(len(data)) > up.size {
		return up.got, ops.Newf(ops.CategoryInvalidInput, "chunk would exceed the announced size of %d bytes", up.size)
	}
	if _, err := up.f.Write(data); err != nil {
		return up.got, ops.Wrap(ops.CategoryInternal, err, "upload file cannot be written")
	}
	_, _ = up.h.Write(data)
	up.got += int64(len(data))
	up.touched = u.now()
	return up.got, nil
}

// commit verifies the archive and loads it through the backend. An
// incomplete upload stays open so the client can finish it; a corrupt or
// loaded one is removed.
func (u *imageUploads) commit(ctx context.Context, principal, id string, be backend.Backend, progress func(string)) (*controlapi.ImageImportResult, error) {
	u.mu.Lock()
	up, err := u.lookupLocked(principal, id)
	if err != nil {
		u.mu.Unlock()
		return nil, err
	}
	if up.got != up.size {
		got, size := up.got, up.size
		u.mu.Unlock()
		return nil, ops.Newf(ops.CategoryPrecondition, "upload is incomplete: %d of %d bytes received", got, size).
			WithRemediation("send the remaining chunks before committing")
	}
	delete(u.items, id)
	u.mu.Unlock()
	defer up.discard()

	got := hex.EncodeToString(up.h.Sum(nil))
	if got != up.want {
		return nil, ops.New(ops.CategoryInvalidInput, "image archive sha256 does not match what the client announced; the transfer is corrupt").
			WithRemediation("re-run the import")
	}
	if err := up.f.Sync(); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "upload file cannot be synced")
	}
	if up.kind == controlapi.ImageKindVM {
		return u.commitVM(ctx, up, got, progress)
	}
	loader, ok := be.(backend.ImageLoader)
	if !ok {
		return nil, ops.New(ops.CategoryUnsupported, "this backend cannot load image archives")
	}
	refs, err := tagPresentImages(ctx, be, up.f, progress)
	if err != nil {
		return nil, err
	}
	tagged := refs != nil
	if refs == nil {
		if _, err := up.f.Seek(0, 0); err != nil {
			return nil, ops.Wrap(ops.CategoryInternal, err, "upload file cannot be rewound")
		}
		if refs, err = loader.LoadImage(ctx, up.f, progress); err != nil {
			return nil, ops.Coerce(err)
		}
	}
	res := &controlapi.ImageImportResult{Refs: refs, Digests: map[string]string{}, Bytes: up.size, SHA256: got, Tagged: tagged}
	for _, ref := range refs {
		if d, err := be.ResolveImage(ctx, ref); err == nil {
			res.Digests[ref] = d
		}
	}
	return res, nil
}

// commitVM stores a guest image bundle in the VM image store; an image the
// store already holds is reported with Tagged, as a container image the
// daemon already had is.
func (u *imageUploads) commitVM(ctx context.Context, up *imageUpload, sha string, progress func(string)) (*controlapi.ImageImportResult, error) {
	if u.vmStore == nil {
		return nil, ops.New(ops.CategoryUnsupported, "this smithd has no guest image store")
	}
	if _, err := up.f.Seek(0, 0); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "upload file cannot be rewound")
	}
	im, present, err := u.vmStore.Import(ctx, up.f, progress)
	if err != nil {
		return nil, err
	}
	tag := im.Manifest.Tag
	return &controlapi.ImageImportResult{Refs: []string{tag}, Digests: map[string]string{tag: im.Manifest.Digest}, Bytes: up.size, SHA256: sha, Tagged: present}, nil
}

// tagPresentImages moves the archive's tags onto images the daemon already
// has instead of loading them again, and returns those tags. It returns
// nil when the archive must be loaded: an image in it is not on the daemon
// yet, the backend cannot tag, or the archive does not say which images it
// carries.
//
// Loading an image the daemon already holds is not harmless: Docker 29
// with the containerd image store then records the image the tag pointed
// at as its parent, which can close a cycle of parents. A pruning delete
// walks that cycle without end; on the reference host (2026-10-22) the refresh's
// clean-up hung for its whole half hour after a rebuild gave a full build
// identical to an earlier one. An image is content-addressed by its ID,
// so moving the tag gives exactly what the load would.
func tagPresentImages(ctx context.Context, be backend.Backend, archive *os.File, progress func(string)) ([]string, error) {
	tagger, ok := be.(backend.ImageTagger)
	if !ok {
		return nil, nil
	}
	if _, err := archive.Seek(0, 0); err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "upload file cannot be rewound")
	}
	entries, err := archiveImages(archive)
	if err != nil || len(entries) == 0 {
		return nil, nil
	}
	present := make([]string, len(entries))
	for i, e := range entries {
		if len(e.tags) == 0 {
			return nil, nil
		}
		for _, id := range e.ids {
			if _, err := be.ResolveImage(ctx, id); err == nil {
				present[i] = id
				break
			}
		}
		if present[i] == "" {
			return nil, nil
		}
	}
	var refs []string
	for i, e := range entries {
		if progress != nil {
			progress(present[i] + " is already on the daemon; moving its tag instead of loading it again")
		}
		for _, tag := range e.tags {
			if err := tagger.TagImage(ctx, present[i], tag); err != nil {
				return nil, ops.Coerce(err)
			}
			refs = append(refs, tag)
		}
	}
	return refs, nil
}

// archiveImage is one image of a `docker save` archive: the IDs the daemon
// may know it by, and its tags.
type archiveImage struct {
	ids  []string
	tags []string
}

// maxArchiveIndexBytes bounds manifest.json and index.json of an archive.
const maxArchiveIndexBytes = 1 << 20

// archiveImages reads the images and tags a `docker save` archive carries.
// A daemon names an image by one of two digests, and the archive carries
// both. Docker's classic image store uses the digest of the image's
// configuration, which manifest.json names as blobs/sha256/<hex> (the OCI
// layout of Docker 25 and later) or <hex>.json (the older layout). The
// containerd image store, Docker 29's default, uses the digest of the
// manifest or index that index.json lists for each tag. An entry whose
// configuration is named any other way fails the whole read.
func archiveImages(archive io.Reader) ([]archiveImage, error) {
	var manifest []struct {
		Config   string   `json:"Config"`
		RepoTags []string `json:"RepoTags"`
	}
	var index struct {
		Manifests []struct {
			Digest      string            `json:"digest"`
			Annotations map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	haveManifest := false
	tr := tar.NewReader(archive)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch hdr.Name {
		case "manifest.json":
			if err := json.NewDecoder(io.LimitReader(tr, maxArchiveIndexBytes)).Decode(&manifest); err != nil {
				return nil, err
			}
			haveManifest = true
		case "index.json":
			if err := json.NewDecoder(io.LimitReader(tr, maxArchiveIndexBytes)).Decode(&index); err != nil {
				return nil, err
			}
		}
	}
	if !haveManifest {
		return nil, errors.New("the archive carries no manifest.json")
	}
	// What index.json lists per tag, by the tag manifest.json uses.
	byTag := map[string][]string{}
	for _, m := range index.Manifests {
		if name := shortImageName(m.Annotations["io.containerd.image.name"]); name != "" && isImageDigest(m.Digest) {
			byTag[name] = append(byTag[name], m.Digest)
		}
	}
	out := make([]archiveImage, 0, len(manifest))
	for _, m := range manifest {
		configHex := strings.TrimSuffix(strings.TrimPrefix(m.Config, "blobs/sha256/"), ".json")
		if !isImageDigest("sha256:" + configHex) {
			return nil, fmt.Errorf("manifest.json names the configuration %q", m.Config)
		}
		img := archiveImage{tags: m.RepoTags}
		for _, tag := range m.RepoTags {
			for _, d := range byTag[tag] {
				if !slices.Contains(img.ids, d) {
					img.ids = append(img.ids, d)
				}
			}
		}
		img.ids = append(img.ids, "sha256:"+configHex)
		out = append(out, img)
	}
	return out, nil
}

// shortImageName writes a reference the way manifest.json's RepoTags do,
// without the default registry and namespace Docker adds in index.json.
func shortImageName(ref string) string {
	ref = strings.TrimPrefix(ref, "docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

// isImageDigest reports whether s is "sha256:" and 64 lowercase hex digits.
func isImageDigest(s string) bool {
	sum, ok := strings.CutPrefix(s, "sha256:")
	return ok && len(sum) == 64 && strings.Trim(sum, "0123456789abcdef") == ""
}

// abort drops an upload.
func (u *imageUploads) abort(principal, id string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	up, err := u.lookupLocked(principal, id)
	if err != nil {
		return err
	}
	delete(u.items, id)
	up.discard()
	return nil
}

// closeAll discards every upload; called when the daemon stops.
func (u *imageUploads) closeAll() {
	u.mu.Lock()
	defer u.mu.Unlock()
	for id, up := range u.items {
		up.discard()
		delete(u.items, id)
	}
}

func (u *imageUploads) lookupLocked(principal, id string) (*imageUpload, error) {
	up, ok := u.items[id]
	if !ok {
		return nil, ops.New(ops.CategoryNotFound, "no such image upload; it was never opened, already committed, or expired").
			WithRemediation("start the import again")
	}
	if up.principal != principal {
		return nil, ops.New(ops.CategoryUnauthorized, "this upload belongs to another caller")
	}
	return up, nil
}

// expireLocked drops uploads nobody touched for imageUploadMaxAge.
func (u *imageUploads) expireLocked() {
	cutoff := u.now().Add(-imageUploadMaxAge)
	for id, up := range u.items {
		if up.touched.Before(cutoff) {
			up.discard()
			delete(u.items, id)
		}
	}
}

func (up *imageUpload) discard() {
	if up.f != nil {
		_ = up.f.Close()
		up.f = nil
	}
	if up.path != "" {
		_ = os.Remove(filepath.Clean(up.path))
	}
}
