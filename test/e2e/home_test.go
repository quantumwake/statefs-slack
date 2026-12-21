// Package e2e holds the end to end scripts. This test needs no cluster.
package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scripts see nothing of the home folder of the person who runs them: not
// an identity, a profile or a kubeconfig, and no identity of the environment.
func TestTheScriptsSeeNoPersonalFiles(t *testing.T) {
	home := t.TempDir()
	planted := []string{".statefs/identity", ".statefs-ai/identity", ".parley/identity", ".kube/config"}
	for _, name := range planted {
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("planted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `set -euo pipefail
. ./home.sh
for f in ` + strings.Join(planted, " ") + `; do [ ! -e "$HOME/$f" ] || echo "sees $f"; done
env | grep -E '^(STATEFS_|KUBECONFIG|XDG_)' || true
echo "docker $DOCKER_CONFIG"
echo "home $HOME"`
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + home, "KUBECONFIG=" + home + "/.kube/config",
		"STATEFS_KEY_FILE=" + home + "/.statefs/identity", "STATEFS_API_KEY=planted", "STATEFS_PRIVATE_KEY=planted",
		"STATEFS_ID_TOKEN=planted", "STATEFS_ID_TOKEN_COMMAND=planted", "STATEFS_TENANT=planted", "STATEFS_DIRECTORY=planted",
		"XDG_CONFIG_HOME=" + home}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || lines[0] != "docker "+home+"/.docker" {
		t.Fatalf("the run sees: %s", out)
	}
	if _, err := os.Stat(strings.TrimPrefix(lines[1], "home ")); !os.IsNotExist(err) {
		t.Fatalf("the temporary home is not removed: %v", err)
	}
}

// Each script reads home.sh before it does anything else.
func TestTheScriptsStartWithAnEmptyHome(t *testing.T) {
	for _, name := range []string{"gateway.sh", "run.sh"} {
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "set -euo pipefail\ncd \"$(dirname \"$0\")/../..\"\n. test/e2e/home.sh\n") {
			t.Errorf("%s does not start with home.sh", name)
		}
	}
}
