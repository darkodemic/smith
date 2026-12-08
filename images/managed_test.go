package images

import (
	"os"
	"strings"
	"testing"
)

// TestManagedSettingsIsTheRecipeFileAndItsDigestHasTheLabelForm: the
// embedded copy is byte for byte the recipe's file, so the label the build
// computes from the recipe directory and the digest the CLI carries agree.
func TestManagedSettingsIsTheRecipeFileAndItsDigestHasTheLabelForm(t *testing.T) {
	onDisk, err := os.ReadFile("interactive/managed-settings.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(ManagedSettings) {
		t.Fatal("the embedded managed settings differ from the recipe's file")
	}
	d := ManagedSettingsDigest()
	if !strings.HasPrefix(d, "sha256:") || len(d) != len("sha256:")+64 || d != DigestOf(onDisk) {
		t.Fatalf("digest = %q", d)
	}
}
