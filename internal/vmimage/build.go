package vmimage

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"

	"github.com/darkodemic/smith/images"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
	internalimages "github.com/darkodemic/smith/internal/images"
	"github.com/darkodemic/smith/internal/ops"
)

// Tools are the host programs the build boot runs. Empty fields are looked
// up on PATH (and, for the ISO writer, among mkisofs, genisoimage and
// xorrisofs).
type Tools struct {
	QEMU    string
	QemuImg string
	MkISO   string
}

// Options describe one guest image build.
type Options struct {
	Lock *imagelock.Lock
	// Spec names the recipe directory (images/vm), the tag, the helper
	// binaries and whether unpinned helpers are tolerated, as for a
	// container build.
	Spec internalimages.Spec
	// SharedDir is the interactive recipe directory, whose home seed and
	// managed settings the guest shares (images/interactive).
	SharedDir string
	// OutDir receives RootfsName, ManifestName and SeedDir; it must not
	// exist yet unless Replace is set.
	OutDir  string
	Replace bool
	// CacheDir keeps downloaded base images by serial.
	CacheDir string
	Tools    Tools
	// MemoryMiB and CPUs size the build boot; the guest installs packages
	// with them, the image is not affected.
	MemoryMiB int
	CPUs      int
	// Timeout bounds the build boot.
	Timeout time.Duration
	// DiskSize is the virtual size of the root disk ("20G"): the cloud
	// image grows into it on first boot.
	DiskSize string
	Log      io.Writer
	// Builder is recorded in the manifest (the smith version).
	Builder string
	// HTTP downloads the base image; nil means a default client.
	HTTP *http.Client
	now  func() time.Time
}

// Prepared is what a build is made of before any network access: the
// arguments, the context and the inputs they hash to.
type Prepared struct {
	Args       map[string]string
	Inputs     internalimages.Inputs
	Unpinned   string
	extra      []internalimages.ExtraFile
	contextTar []byte
}

// Prepare checks the pins, derives the arguments, assembles the context
// from the recipe, the shared files and the helpers, computes the inputs
// and checks the embedded keys against the lock, without a network.
func Prepare(o Options) (*Prepared, error) {
	if o.Spec.Recipe != internalimages.RecipeVM {
		return nil, ops.New(ops.CategoryInvalidInput, "the guest image build takes the vm recipe")
	}
	unpinned, err := internalimages.CheckPins(o.Lock, o.Spec)
	if err != nil {
		return nil, err
	}
	args, err := internalimages.BuildArgs(o.Lock, internalimages.RecipeVM)
	if err != nil {
		return nil, err
	}
	if unpinned != "" {
		args["UNPINNED"] = unpinned
	}
	extra, err := sharedFiles(o.SharedDir)
	if err != nil {
		return nil, err
	}
	contextTar, err := internalimages.ContextTarWith(o.Spec, extra)
	if err != nil {
		return nil, err
	}
	inputs, err := internalimages.ComputeInputs(internalimages.RecipeVM, args, contextTar)
	if err != nil {
		return nil, err
	}
	if err := checkKeyFingerprint(images.UbuntuCloudImageSigningKey, args["BASE_KEY_FINGERPRINT"], "the embedded Ubuntu cloud image signing key"); err != nil {
		return nil, err
	}
	if err := checkKeyFingerprint(images.DockerAptKey, args["DOCKER_KEY_FINGERPRINT"], "the embedded Docker apt key"); err != nil {
		return nil, err
	}
	return &Prepared{Args: args, Inputs: inputs, Unpinned: unpinned, extra: extra, contextTar: contextTar}, nil
}

// Marker is what the guest prints on its serial console at the very end of
// the cloud-config; a build boot without it failed, whatever QEMU's exit
// code says.
const Marker = "SMITH-BUILD-OK"

// Build runs the build boot and writes the image directory.
func Build(ctx context.Context, o Options) (Manifest, error) {
	if o.Log == nil {
		o.Log = io.Discard
	}
	if o.now == nil {
		o.now = time.Now
	}
	if o.Timeout == 0 {
		o.Timeout = 45 * time.Minute
	}
	if o.MemoryMiB == 0 {
		o.MemoryMiB = 4096
	}
	if o.CPUs == 0 {
		o.CPUs = 4
	}
	if o.DiskSize == "" {
		o.DiskSize = "20G"
	}
	// 1. Pins, arguments and inputs, without any network access.
	p, err := Prepare(o)
	if err != nil {
		return Manifest{}, err
	}
	args, inputs, unpinned, extra, contextTar := p.Args, p.Inputs, p.Unpinned, p.extra, p.contextTar
	tools, err := o.Tools.resolve()
	if err != nil {
		return Manifest{}, err
	}
	if err := o.checkOut(); err != nil {
		return Manifest{}, err
	}
	fmt.Fprintf(o.Log, "inputs: %s\n", inputs.Digest)

	// 2. The base image, verified through its signed checksum list.
	base, err := o.fetchBase(ctx, args)
	if err != nil {
		return Manifest{}, err
	}

	// 3. The build directory: cloud-init seed, context ISO, overlay disk.
	work, err := os.MkdirTemp(filepath.Dir(o.OutDir), filepath.Base(o.OutDir)+".build-*")
	if err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "cannot create the build directory next to "+o.OutDir)
	}
	defer func() { _ = os.RemoveAll(work) }()
	userData, err := renderUserData(filepath.Join(o.Spec.Dir, "user-data.tmpl"), args)
	if err != nil {
		return Manifest{}, err
	}
	seedISO, err := writeSeedISO(ctx, tools, work, userData)
	if err != nil {
		return Manifest{}, err
	}
	ctxISO, err := writeContextISO(ctx, tools, work, contextTar)
	if err != nil {
		return Manifest{}, err
	}
	disk := filepath.Join(work, "build.qcow2")
	if out, err := run(ctx, tools.QemuImg, "create", "-q", "-f", "qcow2", "-b", base, "-F", "qcow2", disk, o.DiskSize); err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "qemu-img create failed: "+out)
	}

	// 4. The build boot.
	serial := filepath.Join(work, "serial.log")
	fmt.Fprintf(o.Log, "build boot: %d MiB, %d vCPUs, serial log %s\n", o.MemoryMiB, o.CPUs, serial)
	if err := o.boot(ctx, tools, disk, seedISO, ctxISO, serial); err != nil {
		return Manifest{}, err
	}

	// 5. Flatten and compress, hash, write the manifest and the seed.
	out := filepath.Join(work, "out")
	if err := os.MkdirAll(filepath.Join(out, SeedDir), 0o755); err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "cannot create "+out)
	}
	rootfs := filepath.Join(out, RootfsName)
	fmt.Fprintln(o.Log, "flattening the disk into "+RootfsName)
	if text, err := run(ctx, tools.QemuImg, "convert", "-O", "qcow2", "-c", disk, rootfs); err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "qemu-img convert failed: "+text)
	}
	sum, size, err := hashFile(rootfs)
	if err != nil {
		return Manifest{}, err
	}
	if err := copySeed(extra, filepath.Join(out, SeedDir)); err != nil {
		return Manifest{}, err
	}
	m := Manifest{
		SchemaVersion: SchemaVersion, Recipe: internalimages.RecipeVM, Tag: o.Spec.Tag,
		Digest: "sha256:" + sum, Size: size, BuiltAt: o.now().UTC().Truncate(time.Second),
		BaseSerial: args["BASE_SERIAL"], BaseSHA256: args["BASE_SHA256"], AptSnapshot: args["APT_SNAPSHOT"],
		Components: map[string]string{"docker-ce": args["DOCKER_VERSION"], "mise": args["MISE_VERSION"], "gh": args["GH_VERSION"]},
		Inputs:     inputs, Unpinned: unpinned, Builder: o.Builder,
		// The recipe links both terminal servers and installs a supervisor
		// that reads the terminal's name (images/vm/user-data.tmpl).
		Terminals: config.TerminalProviders(),
	}
	if c, ok := o.Lock.Components["smith-helpers"]; ok {
		m.Components["smith-helpers"] = c.Version
	}
	for _, e := range extra {
		if e.Name == internalimages.ManagedSettingsFile {
			m.ManagedSettings = images.DigestOf(e.Data)
		}
	}
	if err := m.Write(out); err != nil {
		return Manifest{}, err
	}
	if o.Replace {
		if err := os.RemoveAll(o.OutDir); err != nil {
			return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "cannot replace "+o.OutDir)
		}
	}
	if err := os.Rename(out, o.OutDir); err != nil {
		return Manifest{}, ops.Wrap(ops.CategoryBackend, err, "cannot move the image into "+o.OutDir)
	}
	fmt.Fprintf(o.Log, "built %s as %s (%d bytes) in %s\n", m.Tag, m.Digest, m.Size, o.OutDir)
	return m, nil
}

func (o Options) checkOut() error {
	if o.OutDir == "" {
		return ops.New(ops.CategoryInvalidInput, "the guest image build needs an output directory")
	}
	if _, err := os.Stat(o.OutDir); err == nil && !o.Replace {
		return ops.New(ops.CategoryConflict, o.OutDir+" exists").WithRemediation("remove it or pass --replace")
	}
	return os.MkdirAll(filepath.Dir(o.OutDir), 0o755)
}

func (t Tools) resolve() (Tools, error) {
	look := func(name string, candidates ...string) (string, error) {
		if name != "" {
			if _, err := os.Stat(name); err != nil {
				return "", ops.Wrap(ops.CategoryPrecondition, err, "tool not found: "+name)
			}
			return name, nil
		}
		for _, c := range candidates {
			if p, err := exec.LookPath(c); err == nil {
				return p, nil
			}
		}
		return "", ops.New(ops.CategoryPrecondition, "none of "+strings.Join(candidates, ", ")+" is on PATH").
			WithRemediation("install the QEMU and ISO tools the VM backend needs (ADR-0037 D1: qemu-system-x86, qemu-img, cdrtools or genisoimage)")
	}
	var err error
	if t.QEMU, err = look(t.QEMU, "qemu-system-x86_64"); err != nil {
		return t, err
	}
	if t.QemuImg, err = look(t.QemuImg, "qemu-img"); err != nil {
		return t, err
	}
	if t.MkISO, err = look(t.MkISO, "mkisofs", "genisoimage", "xorrisofs"); err != nil {
		return t, err
	}
	return t, nil
}

// sharedFiles collects the home seed and the managed settings of the
// interactive recipe for the guest's context, under the names the
// cloud-config expects (seed/..., managed-settings.json).
func sharedFiles(dir string) ([]internalimages.ExtraFile, error) {
	if dir == "" {
		return nil, ops.New(ops.CategoryInvalidInput, "the guest image build needs the shared recipe directory (images/interactive)")
	}
	var out []internalimages.ExtraFile
	settings, err := os.ReadFile(filepath.Join(dir, internalimages.ManagedSettingsFile))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the shared "+internalimages.ManagedSettingsFile)
	}
	out = append(out, internalimages.ExtraFile{Name: internalimages.ManagedSettingsFile, Data: settings})
	seed := filepath.Join(dir, "seed")
	var files []string
	err = filepath.WalkDir(seed, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return ops.New(ops.CategoryPolicy, "symlinks are not allowed in the seed: "+path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		if e, ok := ops.As(err); ok {
			return nil, e
		}
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the shared seed "+seed)
	}
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the shared seed file "+rel)
		}
		out = append(out, internalimages.ExtraFile{Name: filepath.ToSlash(rel), Data: data})
	}
	return out, nil
}

// copySeed writes the seed part of the context (seed/...) into dir, so the
// host-side volume init can copy it into a fresh home.
func copySeed(extra []internalimages.ExtraFile, dir string) error {
	for _, e := range extra {
		rel, ok := strings.CutPrefix(e.Name, "seed/")
		if !ok {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(dst))
		}
		if err := os.WriteFile(dst, e.Data, 0o644); err != nil {
			return ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
		}
	}
	return nil
}

// checkKeyFingerprint parses an armored key and requires its primary key
// fingerprint to be the one the lock pins.
func checkKeyFingerprint(armored []byte, want, what string) error {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil {
		return ops.Wrap(ops.CategoryInternal, err, what+" does not parse")
	}
	if len(ring) != 1 {
		return ops.Newf(ops.CategoryInternal, "%s holds %d keys, expected one", what, len(ring))
	}
	got := strings.ToUpper(hex.EncodeToString(ring[0].PrimaryKey.Fingerprint))
	if got != strings.ToUpper(want) {
		return ops.Newf(ops.CategoryPolicy, "%s has fingerprint %s, the lock pins %s", what, got, want)
	}
	return nil
}

// maxSumsBytes bounds the checksum list and its signature.
const maxSumsBytes = 1 << 20

// fetchBase returns the path of the verified base image in the cache,
// downloading it when it is absent or does not hash to the lock's value.
// The checksum list is fetched with its detached signature, checked against
// the embedded key, and must name the image with the lock's SHA-256.
func (o Options) fetchBase(ctx context.Context, args map[string]string) (string, error) {
	client := o.HTTP
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Hour}
	}
	sums, err := getBounded(ctx, client, args["BASE_SUMS_URL"], maxSumsBytes)
	if err != nil {
		return "", err
	}
	sig, err := getBounded(ctx, client, args["BASE_SUMS_URL"]+".gpg", maxSumsBytes)
	if err != nil {
		return "", err
	}
	ring, _ := openpgp.ReadArmoredKeyRing(bytes.NewReader(images.UbuntuCloudImageSigningKey))
	if _, err := openpgp.CheckDetachedSignature(ring, bytes.NewReader(sums), bytes.NewReader(sig), nil); err != nil {
		if _, err2 := openpgp.CheckArmoredDetachedSignature(ring, bytes.NewReader(sums), bytes.NewReader(sig), nil); err2 != nil {
			return "", ops.Wrap(ops.CategoryPolicy, err, "the base image checksum list is not signed by the Ubuntu cloud image key")
		}
	}
	name := filepath.Base(args["BASE_URL"])
	listed := ""
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == name {
			listed = strings.ToLower(f[0])
		}
	}
	if listed == "" {
		return "", ops.New(ops.CategoryPolicy, "the signed checksum list does not name "+name)
	}
	if listed != strings.ToLower(args["BASE_SHA256"]) {
		return "", ops.Newf(ops.CategoryPolicy, "the signed checksum list says %s for %s, the lock pins %s", listed, name, args["BASE_SHA256"]).
			WithRemediation("the serial was republished or the lock is stale; re-pin image.vm.base from the simplestreams index")
	}
	dir := filepath.Join(o.CacheDir, "ubuntu-cloud", args["BASE_SERIAL"])
	path := filepath.Join(dir, name)
	if sum, _, err := hashFile(path); err == nil && sum == listed {
		fmt.Fprintf(o.Log, "base: %s (serial %s) from the cache, sha256 verified\n", name, args["BASE_SERIAL"])
		return path, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create the base image cache "+dir)
	}
	fmt.Fprintf(o.Log, "base: downloading %s\n", args["BASE_URL"])
	tmp, err := os.CreateTemp(dir, name+".part-*")
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create a download file in "+dir)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, args["BASE_URL"], nil)
	if err != nil {
		return "", ops.Wrap(ops.CategoryInvalidInput, err, "bad base image url")
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "downloading the base image failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", ops.Newf(ops.CategoryBackend, "downloading the base image failed: HTTP %d", resp.StatusCode)
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxBundleFileBytes)); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "downloading the base image failed")
	}
	if err := tmp.Close(); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot finish the base image download")
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != listed {
		return "", ops.Newf(ops.CategoryPolicy, "the downloaded base image hashes to %s, the signed list says %s", got, listed)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot move the base image into the cache")
	}
	return path, nil
}

func getBounded(ctx context.Context, client *http.Client, url string, limit int64) ([]byte, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, ops.New(ops.CategoryPolicy, "the base image must come over https: "+url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "bad url "+url)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "fetching "+url+" failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, ops.Newf(ops.CategoryBackend, "fetching %s failed: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryBackend, err, "fetching "+url+" failed")
	}
	if int64(len(data)) > limit {
		return nil, ops.Newf(ops.CategoryPolicy, "%s is larger than %d bytes", url, limit)
	}
	return data, nil
}

// templateData is what user-data.tmpl sees.
type templateData struct {
	Args      map[string]string
	DockerKey string
}

// RenderUserData renders the recipe's cloud-config template for args.
func renderUserData(path string, args map[string]string) ([]byte, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "cannot read the cloud-config template "+path)
	}
	tmpl, err := template.New("user-data").Funcs(template.FuncMap{
		"indent": func(n int, s string) string {
			pad := strings.Repeat(" ", n)
			lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
			for i, l := range lines {
				lines[i] = pad + l
			}
			return strings.Join(lines, "\n")
		},
	}).Option("missingkey=error").Parse(string(src))
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the cloud-config template does not parse")
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, templateData{Args: args, DockerKey: string(images.DockerAptKey)}); err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the cloud-config template does not render")
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("#cloud-config")) {
		return nil, ops.New(ops.CategoryInvalidInput, "the rendered user-data must start with #cloud-config")
	}
	return buf.Bytes(), nil
}

// RenderUserData is renderUserData for tests and --print-user-data.
func RenderUserData(lock *imagelock.Lock, recipeDir string) ([]byte, error) {
	args, err := internalimages.BuildArgs(lock, internalimages.RecipeVM)
	if err != nil {
		return nil, err
	}
	return renderUserData(filepath.Join(recipeDir, "user-data.tmpl"), args)
}

// writeSeedISO writes the NoCloud seed: user-data and meta-data on an ISO
// labelled cidata, which cloud-init finds without any network.
func writeSeedISO(ctx context.Context, tools Tools, work string, userData []byte) (string, error) {
	dir := filepath.Join(work, "seed-iso")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot create "+dir)
	}
	meta := "instance-id: smith-vm-build\nlocal-hostname: smith-vm-build\n"
	if err := os.WriteFile(filepath.Join(dir, "user-data"), userData, 0o644); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write user-data")
	}
	if err := os.WriteFile(filepath.Join(dir, "meta-data"), []byte(meta), 0o644); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "cannot write meta-data")
	}
	iso := filepath.Join(work, "seed.iso")
	if out, err := run(ctx, tools.MkISO, "-quiet", "-output", iso, "-volid", "cidata", "-joliet", "-rock", filepath.Join(dir, "user-data"), filepath.Join(dir, "meta-data")); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "writing the seed ISO failed: "+out)
	}
	return iso, nil
}

// writeContextISO unpacks the build context (the recipe files, the shared
// files and context/bin) into a directory and writes it as an ISO labelled
// smithctx, with the helpers under bin/ where the cloud-config copies them
// from.
func writeContextISO(ctx context.Context, tools Tools, work string, contextTar []byte) (string, error) {
	dir := filepath.Join(work, "context")
	tr := tar.NewReader(bytes.NewReader(contextTar))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", ops.Wrap(ops.CategoryInternal, err, "cannot read the build context")
		}
		name := hdr.Name
		if rest, ok := strings.CutPrefix(name, "context/bin/"); ok {
			name = "bin/" + rest
		}
		if strings.Contains(name, "..") || filepath.IsAbs(name) {
			return "", ops.New(ops.CategoryPolicy, "build context names a path outside its directory: "+hdr.Name)
		}
		dst := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot create "+filepath.Dir(dst))
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxBundleFileBytes))
		if err != nil {
			return "", ops.Wrap(ops.CategoryInternal, err, "cannot read "+hdr.Name+" from the build context")
		}
		perm := hdr.Mode & 0o755
		if err := os.WriteFile(dst, data, os.FileMode(perm)); err != nil {
			return "", ops.Wrap(ops.CategoryBackend, err, "cannot write "+dst)
		}
	}
	iso := filepath.Join(work, "context.iso")
	if out, err := run(ctx, tools.MkISO, "-quiet", "-output", iso, "-volid", "smithctx", "-joliet", "-rock", dir); err != nil {
		return "", ops.Wrap(ops.CategoryBackend, err, "writing the context ISO failed: "+out)
	}
	return iso, nil
}

// boot runs QEMU until the guest powers itself off, then requires the
// marker on the serial console.
func (o Options) boot(ctx context.Context, tools Tools, disk, seedISO, ctxISO, serial string) error {
	bctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	argv := []string{
		"-machine", "q35,accel=kvm", "-cpu", "host", "-smp", strconv.Itoa(o.CPUs), "-m", strconv.Itoa(o.MemoryMiB),
		"-drive", "file=" + disk + ",if=virtio,format=qcow2,cache=none",
		"-drive", "file=" + seedISO + ",if=virtio,format=raw,readonly=on",
		"-drive", "file=" + ctxISO + ",if=virtio,format=raw,readonly=on",
		"-netdev", "passt,id=net0", "-device", "virtio-net-pci,netdev=net0",
		"-display", "none", "-serial", "file:" + serial, "-no-reboot",
	}
	cmd := exec.CommandContext(bctx, tools.QEMU, argv...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	start := o.now()
	err := cmd.Run()
	tail := serialTail(serial)
	switch {
	case bctx.Err() != nil && ctx.Err() == nil:
		return ops.Newf(ops.CategoryBackend, "the build boot did not finish within %s", o.Timeout).
			WithRemediation("the guest did not power off; the serial log ends with:\n" + tail)
	case err != nil:
		return ops.Wrap(ops.CategoryBackend, err, "qemu failed: "+strings.TrimSpace(stderr.String())).
			WithRemediation("serial log ends with:\n" + tail)
	}
	if !strings.Contains(tail, Marker) {
		data, _ := os.ReadFile(serial)
		if !bytes.Contains(data, []byte(Marker)) {
			return ops.New(ops.CategoryBackend, "the guest powered off without reaching the end of its cloud-config (no "+Marker+" on the console)").
				WithRemediation("the serial log ends with:\n" + tail)
		}
	}
	fmt.Fprintf(o.Log, "build boot finished in %s\n", o.now().Sub(start).Round(time.Second))
	return nil
}

func serialTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "(no serial log)"
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > 25 {
		lines = lines[len(lines)-25:]
	}
	return strings.Join(lines, "\n")
}

func run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func hashFile(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", 0, ops.New(ops.CategoryNotFound, path+" does not exist")
		}
		return "", 0, ops.Wrap(ops.CategoryBackend, err, "cannot open "+path)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, ops.Wrap(ops.CategoryBackend, err, "cannot read "+path)
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
