package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMachineEnvironmentRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "environment")
	const original = "# session settings\nLANG=en_US.UTF-8\n"
	if err := os.WriteFile(path, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	const key = "sk-example"
	for _, verb := range []string{"check", "set", "set", "status", "restore", "restore"} {
		if err := editEnvironment(path, verb, key); err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != original {
		t.Fatalf("unrelated environment settings changed: %v", err)
	}
	if err := os.WriteFile(path, []byte(original+"CLIRELAY_API_KEY=existing\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"check", "set", "restore"} {
		if err := editEnvironment(path, verb, key); err == nil {
			t.Fatalf("%s accepted an unmanaged value", verb)
		}
	}
}

func TestExplicitReplacementCollapsesExistingAssignments(t *testing.T) {
	path := filepath.Join(t.TempDir(), "environment")
	const input = "# Keep this\nCLIRELAY_API_KEY=old\nexport CLIRELAY_API_KEY=\"another\"\nLANG=C\n"
	if err := os.WriteFile(path, []byte(input), 0644); err != nil {
		t.Fatal(err)
	}
	if err := editEnvironment(path, "set", "new"); err == nil {
		t.Fatal("unexpected implicit overwrite")
	}
	if err := editEnvironment(path, "replace", "new"); err != nil {
		t.Fatal(err)
	}
	result, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(result) != "# Keep this\nLANG=C\nCLIRELAY_API_KEY=new\n" {
		t.Error("replacement dropped other lines or retained multiple keys")
	}
}
