package sandbox

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path"
	"strings"

	"github.com/darkodemic/smith/internal/backend"
	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/ops"
	"github.com/darkodemic/smith/internal/store"
	"github.com/darkodemic/smith/internal/transfers"
)

// ImportOptions tune an import.
type ImportOptions struct {
	// Name is the sandbox name on this host; empty reuses the exported one.
	Name string
	// Adapter overrides the exported adapter, for a host without it.
	Adapter string
	// Project overrides the project the archive names. The project decides
	// which grants the imported sandbox inherits, so the archive's word on
	// it is a warning, not a decision.
	Project string
	// DryRun validates the archive and reports what would be created.
	DryRun bool
	// Profile overrides the exported trust profile, the way a container
	// sandbox moves to the VM backend (ADR-0037 D8): `vm` or a canonical
	// name; the policy decides whether the host runs it.
	Profile string
}

// ImportPlan is what an import will create.
type ImportPlan struct {
	Manifest  ExportManifest `json:"manifest"`
	Name      string         `json:"name"`
	SandboxID string         `json:"sandbox_id,omitempty"`
	Created   bool           `json:"created"`
	Warnings  []string       `json:"warnings,omitempty"`
	// Profile, Image, Terminal and Network are what the sandbox is created
	// with, the archive's choices among them included, so that a front end
	// can say them before an import: the trust profile, the image
	// reference (empty for the host's default of the profile), the
	// terminal provider and the network mode. HostImage is the host's
	// default image of that profile.
	Profile   string `json:"profile"`
	Image     string `json:"image,omitempty"`
	HostImage string `json:"host_image,omitempty"`
	Terminal  string `json:"terminal,omitempty"`
	Network   string `json:"network"`
}

// Import validates an export archive and, unless it is a dry run, creates a
// new sandbox from it: new identifiers, new volumes and no grants. The
// conversation identity of the source sandbox is restored so the agent can
// continue it; credentials and host policy are not part of the archive and
// are approved again on this host.
func (s *Service) Import(ctx context.Context, oc OpContext, r io.Reader, opts ImportOptions) (*ImportPlan, error) {
	dir, err := s.spoolDir()
	if err != nil {
		return nil, err
	}
	archive, err := spoolExport(ctx, r, dir)
	if err != nil {
		return nil, err
	}
	defer archive.remove()
	manifest := archive.manifest
	plan := &ImportPlan{Manifest: *manifest, Name: manifest.Sandbox.Name}
	if opts.Name != "" {
		plan.Name = opts.Name
	}
	if err := ValidateName(plan.Name); err != nil {
		return nil, err
	}
	adapter := manifest.Sandbox.Adapter
	if opts.Adapter != "" {
		adapter = opts.Adapter
	}
	if _, err := s.adapter(adapter); err != nil {
		return nil, ops.Newf(ops.CategoryPrecondition, "the export needs agent adapter %q, which this host does not have", adapter).
			WithRemediation("import with --agent naming an adapter this host provides")
	}
	if manifest.Sandbox.AuthProfile != "" {
		plan.Warnings = append(plan.Warnings, "the source sandbox used auth profile "+manifest.Sandbox.AuthProfile+"; grant a profile on this host before starting the agent")
	}
	if manifest.Sandbox.ConfigProfile != "" {
		plan.Warnings = append(plan.Warnings, "the source sandbox used configuration profile "+manifest.Sandbox.ConfigProfile+"; its files are restored as sandbox content, and no host source is registered by this import")
	}
	if manifest.Sandbox.Setup != "" {
		plan.Warnings = append(plan.Warnings, "the source sandbox used the agent setup "+manifest.Sandbox.Setup+"; the imported sandbox gets the setup this host gives a new sandbox (a default setup of its project or of this host), or one bound with smith setup bind")
	}
	// The manifest is information from the archive, not a decision: the
	// project decides which grants the sandbox inherits, and the image is
	// this host's choice.
	projectName := manifest.Sandbox.Project
	if opts.Project != "" {
		projectName = opts.Project
	} else if projectName != "" {
		if _, err := s.store.GetProjectByName(ctx, projectName); err == nil {
			plan.Warnings = append(plan.Warnings, "the archive names project "+projectName+", which is registered here: the imported sandbox inherits its grants (pass --project to choose another)")
		} else {
			plan.Warnings = append(plan.Warnings, "the archive names project "+projectName+", which is not registered here; the name is kept as a label")
		}
	}
	if existing, err := s.store.GetSandboxByName(ctx, plan.Name); err == nil && existing != nil {
		return nil, ops.Newf(ops.CategoryConflict, "sandbox %s already exists on this host", plan.Name).
			WithRemediation("import with --name NEW to pick another name")
	}
	archiver, ok := s.backend.(backend.VolumeArchiver)
	if !ok {
		return nil, ops.New(ops.CategoryUnsupported, "this backend cannot restore sandbox volumes")
	}
	// Every volume archive is validated and its checksum verified before the
	// sandbox exists, so a corrupt or tampered archive never leaves a
	// half-created sandbox behind.
	mountRoles := map[string]string{"workspace": "workspace", "home": "home", "cache": "cache"}
	profile := manifest.Sandbox.Profile
	if opts.Profile != "" {
		normalized, ok := backend.NormalizeProfile(opts.Profile)
		if !ok {
			return nil, ops.New(ops.CategoryInvalidInput, "unknown trust profile "+opts.Profile).
				WithRemediation("use container-interactive, container-headless, vm-isolated or vm")
		}
		profile = string(normalized)
		if profile != manifest.Sandbox.Profile {
			plan.Warnings = append(plan.Warnings, "the archive was exported from the "+manifest.Sandbox.Profile+" profile; the sandbox is created with "+profile)
		}
	}
	// The home in the archive holds the state of the terminal server the
	// sandbox ran, so an interactive import keeps that terminal whatever
	// this host's default is (ADR-0038 D3).
	terminalName := ""
	if p, ok := backend.NormalizeProfile(profile); ok && p.Interactive() {
		terminalName = config.TerminalHerdrTUI
		var exported Policy
		if err := json.Unmarshal(manifest.Sandbox.Policy, &exported); err == nil && exported.TerminalProvider() != "" {
			terminalName = exported.TerminalProvider()
		}
	}
	// The image is this host's choice: the archive's reference is kept when
	// the profile stays, and the warning compares it with the default of
	// that profile (the guest image for a VM); a profile change drops it.
	if hostDefault := s.defaultImage(backend.Profile(profile)); hostDefault != "" && manifest.Sandbox.ImageRef != "" && profile == manifest.Sandbox.Profile && manifest.Sandbox.ImageRef != hostDefault {
		plan.Warnings = append(plan.Warnings, "the archive was made with image "+manifest.Sandbox.ImageRef+"; this host's default is "+hostDefault+", and the sandbox is created with the archive's image reference as this host resolves it")
	}
	plan.Profile, plan.Terminal, plan.Network = profile, terminalName, manifest.Sandbox.Network
	plan.HostImage = s.defaultImage(backend.Profile(profile))
	if profile == manifest.Sandbox.Profile {
		plan.Image = manifest.Sandbox.ImageRef
	}
	prepared := map[string]*os.File{}
	for _, v := range manifest.Volumes {
		if _, ok := mountRoles[v.Role]; !ok {
			plan.Warnings = append(plan.Warnings, "archive holds an unknown volume role "+v.Role+"; it will be skipped")
			continue
		}
		if v.Role == "cache" && profile == string(backend.ProfileVMIsolated) {
			// A VM sandbox has its Docker disk and no cache share of its
			// own; the cache of a container sandbox stays in the archive.
			return nil, ops.New(ops.CategoryInvalidInput, "the archive carries a cache volume, which a "+profile+" sandbox has no place for").
				WithRemediation("export the sandbox without --include-cache, or import it with its original profile")
		}
		f, ok := archive.entries[v.Entry]
		if !ok {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the archive names %s but does not contain it", v.Entry)
		}
		if _, twice := prepared[v.Role]; twice {
			return nil, ops.Newf(ops.CategoryInvalidInput, "the archive names the %s volume twice", v.Role)
		}
		digest, err := checkVolume(f)
		if err != nil {
			return nil, err
		}
		if digest != v.SHA256 {
			return nil, ops.Newf(ops.CategoryInvalidInput, "%s does not match its checksum; the archive is corrupt or was modified", v.Entry).
				WithCode("EXPORT_CHECKSUM_MISMATCH")
		}
		prepared[v.Role] = f
	}
	if opts.DryRun {
		return plan, nil
	}
	// The restore writes about what the spool holds once more, on the
	// disk of the state directory for a VM sandbox and often for the
	// container runtime too, while the spool and the upload still exist.
	if err := transfers.Room(dir, archive.bytes); err != nil {
		return nil, err
	}
	// On a profile change the exported image belongs to the other
	// backend, and plan.Image is empty: the host's default image of the
	// new profile applies.
	req := CreateRequest{Name: plan.Name, Project: projectName, Adapter: adapter,
		Profile: profile, Terminal: terminalName, Network: plan.Network, Image: plan.Image}
	info, err := s.Create(ctx, oc, req)
	if err != nil {
		return nil, err
	}
	plan.SandboxID = info.Sandbox.ID
	// The restore runs as its own operation under the sandbox lock: a
	// `start --all` between the create and the restore would otherwise
	// start the empty sandbox and the archive would land over a running
	// runtime's volumes. The idempotency key stays with the create.
	soc := OpContext{Principal: oc.Principal, Deadline: oc.Deadline}
	err = s.run(ctx, soc, "import-restore", info.Sandbox.ID, map[string]any{"name": plan.Name}, nil, func(ctx context.Context, op *store.Operation) (any, error) {
		return nil, s.restoreImported(ctx, info.Sandbox.ID, archiver, prepared, manifest)
	})
	if err != nil {
		return nil, err
	}
	plan.Created = true
	return plan, nil
}

// restoreImported writes the archived volumes into the freshly created
// sandbox and carries the conversation identity over; the caller holds the
// sandbox lock.
func (s *Service) restoreImported(ctx context.Context, sandboxID string, archiver backend.VolumeArchiver, prepared map[string]*os.File, manifest *ExportManifest) error {
	sess, err := s.store.GetSandbox(ctx, sandboxID)
	if err != nil {
		return err
	}
	if RuntimeState(sess.ObservedRuntimeState) != RuntimeStopped {
		return ops.Newf(ops.CategoryConflict, "sandbox %s is %s; the archive can only be restored into a stopped sandbox", sess.Name, sess.ObservedRuntimeState)
	}
	policy, err := s.loadPolicy(sess)
	if err != nil {
		return err
	}
	spec := offlineSpec(sess, policy)
	mounts := map[string]string{"workspace": policy.Workspace, "home": policy.Home, "cache": "/cache"}
	for role, f := range prepared {
		mount := mounts[role]
		// The spool file was validated above and nobody else writes it; the
		// stream rewrites it for the extract as it goes.
		r, stop, err := volumeStream(f, mountBase(mount))
		if err != nil {
			return err
		}
		err = archiver.RestoreVolume(ctx, spec, mount, r)
		if werr := stop(); err == nil {
			err = werr
		}
		if err != nil {
			return ops.Coerce(err)
		}
	}
	// The conversation identity travels with the export so the agent can
	// continue it; nothing else about the agent is restored.
	if since := manifest.Sandbox.ConversationPendingSince; manifest.Sandbox.NativeSessionID != "" || since != "" {
		if binding, err := s.store.GetAgentBinding(ctx, sess.ID); err == nil {
			binding.NativeSessionID = manifest.Sandbox.NativeSessionID
			binding.NativeSource = manifest.Sandbox.NativeSource
			if binding.NativeSessionID == "" {
				// The conversation was never named on the exporting host;
				// the first start looks for it in the restored home.
				binding.LaunchConfig, _ = json.Marshal(PendingConversation{Since: since})
			}
			binding.UpdatedAt = s.now()
			if err := s.store.UpsertAgentBinding(ctx, binding); err != nil {
				return err
			}
		}
	}
	return nil
}

// SafeVolumeLink reports whether a symbolic link at rel (a slash path
// relative to the volume root) with the given target stays inside the
// volume: the target is relative and, resolved against the link's
// directory, never climbs above the root. Such links are the workspace's
// own (node_modules/.bin, a tool's current -> versioned directory) and
// travel with an export; every other link is dropped or refused.
func SafeVolumeLink(rel, target string) bool {
	if target == "" || strings.HasPrefix(target, "/") || strings.ContainsRune(target, 0) {
		return false
	}
	resolved := path.Clean(path.Join(path.Dir(rel), target))
	return resolved != ".." && !strings.HasPrefix(resolved, "../") && !strings.HasPrefix(resolved, "/")
}
