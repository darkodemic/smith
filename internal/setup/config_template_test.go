package setup

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/darkodemic/smith/internal/config"
	"github.com/darkodemic/smith/internal/imagelock"
)

func renderedConfig(t *testing.T, cfg *config.Config, reference bool) string {
	t.Helper()
	out, err := RenderConfig(cfg, reference)
	if err != nil {
		t.Fatalf("RenderConfig: %v", err)
	}
	return out
}

func parseConfig(t *testing.T, doc string) *config.Config {
	t.Helper()
	cfg, err := config.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("rendered configuration must parse: %v\n%s", err, doc)
	}
	return cfg
}

// requireSame fails with the differing keys, which say more than two struct
// dumps.
func requireSame(t *testing.T, what string, got, want *config.Config) {
	t.Helper()
	if d := config.Diff(got, want); len(d) > 0 {
		t.Fatalf("%s differs from the configuration it was rendered from: %+v", what, d)
	}
}

// TestRenderedConfigIsTheConfigItWasRenderedFrom: the template writes every
// value explicitly (ADR-0034 D1), so parsing it gives back the configuration
// exactly, for the defaults and for a configuration that sets the optional
// blocks the defaults leave out.
func TestRenderedConfigIsTheConfigItWasRenderedFrom(t *testing.T) {
	base := InstalledConfig("/etc/smith/config.yaml", true)
	for _, reference := range []bool{false, true} {
		requireSame(t, "installed defaults", parseConfig(t, renderedConfig(t, base, reference)), base)
	}

	custom := *InstalledConfig("/etc/smith/config.yaml", true)
	custom.SandboxDefaults.Image = "smith-runtime:pinned"
	custom.SandboxDefaults.Egress = "public"
	custom.SandboxDefaults.AgentModel = map[string]string{"claude": "claude-opus-5-5", "codex": "gpt-6.1-sol"}
	custom.Egress.Mode = "public"
	custom.Egress.PublicPorts = []int{443, 80}
	custom.Egress.Gateway = "10.0.2.2"
	quota := 1.5
	custom.Resources.SandboxDefaults.CPUQuota = &quota
	custom.Auth.SecretDir = "/srv/smith-secrets"
	custom.ImageRefresh.Window = "22:00-04:00"
	custom.ImageRefresh.Components = map[string]config.ImageRefreshComponent{
		"claude-code": {Channel: "latest"},
		"herdr":       {Follow: "none", MinAge: "72h"},
	}
	doc := renderedConfig(t, &custom, false)
	requireSame(t, "custom configuration", parseConfig(t, doc), &custom)
	if !strings.Contains(doc, "\n  image: smith-runtime:pinned\n") {
		t.Fatalf("a pinned image must be written in effect:\n%s", doc)
	}

	empty := *InstalledConfig("/etc/smith/config.yaml", true)
	empty.SandboxDefaults.AgentModel = nil
	got := parseConfig(t, renderedConfig(t, &empty, false))
	if len(got.SandboxDefaults.AgentModel) != 0 {
		t.Fatalf("an empty agent_model must stay empty, got %v", got.SandboxDefaults.AgentModel)
	}
}

// TestRenderedConfigLeavesOnlyTheImageAndExamplesCommented: the image the
// lock builds is the one value the file does not pin (ADR-0034 D2); every
// other `#key:` line is an example.
func TestRenderedConfigLeavesOnlyTheImageAndExamplesCommented(t *testing.T) {
	doc := renderedConfig(t, InstalledConfig("/etc/smith/config.yaml", true), false)
	if !strings.Contains(doc, "\n  #image: "+config.Default().SandboxDefaults.Image+"\n") {
		t.Fatalf("the default image must be written commented out:\n%s", doc)
	}
	commented := regexp.MustCompile(`(?m)^\s*#([a-z_-]+):`).FindAllStringSubmatch(doc, -1)
	var keys []string
	for _, m := range commented {
		keys = append(keys, m[1])
	}
	want := "image,claude,components,claude-code,channel,codex-cli,min_age,herdr,follow"
	if strings.Join(keys, ",") != want {
		t.Fatalf("commented keys = %s, want %s", strings.Join(keys, ","), want)
	}
}

// TestUncommentedConfigStillParses: removing the `#` of every option line
// must give a valid configuration, so no example in the file is wrong.
func TestUncommentedConfigStillParses(t *testing.T) {
	doc := renderedConfig(t, InstalledConfig("/etc/smith/config.yaml", true), false)
	uncommented := regexp.MustCompile(`(?m)^(\s*)#([a-z_-]+:)`).ReplaceAllString(doc, "$1$2")
	cfg := parseConfig(t, uncommented)
	if cfg.SandboxDefaults.AgentModel["claude"] == "" || cfg.ImageRefresh.Components["herdr"].Follow != "none" {
		t.Fatalf("the examples must take effect once uncommented: %+v %+v", cfg.SandboxDefaults.AgentModel, cfg.ImageRefresh.Components)
	}
}

// TestEveryConfigKeyIsInTheTemplate: a field added to config.Config without
// a line in the template would be missing from every installed file and
// from the reference copy, undocumented.
func TestEveryConfigKeyIsInTheTemplate(t *testing.T) {
	raw, err := templateFS.ReadFile("templates/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	template := string(raw)
	var walk func(prefix string, typ reflect.Type)
	walk = func(prefix string, typ reflect.Type) {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || name == "" || name == "-" {
				continue
			}
			key := prefix + name
			if !regexp.MustCompile(`(?m)^\s*#?` + regexp.QuoteMeta(name) + `:`).MatchString(template) {
				t.Errorf("%s has no line in templates/config.yaml", key)
			}
			if f.Type.Kind() == reflect.Struct {
				walk(key+".", f.Type)
			}
			if f.Type.Kind() == reflect.Map && f.Type.Elem().Kind() == reflect.Struct {
				walk(key+".<name>.", f.Type.Elem())
			}
		}
	}
	walk("", reflect.TypeOf(config.Config{}))
}

// TestDefaultImageIsTheImageTheLockBuilds: the file leaves the image
// commented because the default follows the lock (ADR-0034 D2); that holds
// only while the two agree.
func TestDefaultImageIsTheImageTheLockBuilds(t *testing.T) {
	raw, err := os.ReadFile("../../images/versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	lock, err := imagelock.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if want := lock.Image.Name + ":" + lock.Image.Tag; config.Default().SandboxDefaults.Image != want {
		t.Fatalf("config.Default image = %q, the lock builds %q", config.Default().SandboxDefaults.Image, want)
	}
}

// TestInstallWritesTheReferenceCopyEveryTime: the reference copy carries this
// version's defaults whether or not the configuration exists (ADR-0034 D4),
// and is a generated file that uninstall removes.
func TestInstallWritesTheReferenceCopyEveryTime(t *testing.T) {
	for _, exists := range []bool{false, true} {
		p, err := Build(Inputs{Config: config.Default(), Lock: testLock(t), LockContent: "lock", Facts: refHostFacts(t), Operator: "alice",
			ConfigExists: exists, DistDir: "/opt/dist", DistFiles: allBinaries, Completions: testCompletions})
		if err != nil {
			t.Fatal(err)
		}
		var ref *FileChange
		for _, fc := range findStep(t, p, "directories").Files {
			if fc.Path == "/etc/smith/config.reference.yaml" {
				ref = &fc
			}
		}
		if ref == nil {
			t.Fatalf("exists=%v: the reference copy is not planned", exists)
		}
		if !strings.HasPrefix(ref.Content, "# /etc/smith/config.reference.yaml — reference only") {
			t.Fatalf("the reference copy must say it is not read:\n%s", ref.Content[:200])
		}
		requireSame(t, "reference copy", parseConfig(t, ref.Content), InstalledConfig("/etc/smith/config.yaml", true))
		rec, ok := p.State.Installed.file("/etc/smith/config.reference.yaml")
		if !ok || rec.Editable {
			t.Fatalf("the reference copy must be a generated file: %+v %v", rec, ok)
		}
	}
}
