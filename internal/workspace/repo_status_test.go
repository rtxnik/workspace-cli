package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProbeRepoIgnoresInvokingRepository(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	initRepo := func(name string) string {
		dir := filepath.Join(root, name)
		for _, args := range [][]string{
			{"init", "-b", name, dir},
			{"-C", dir, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "initial"},
		} {
			cmd := exec.Command("git", args...)
			cmd.Env = []string{"HOME=" + root, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1"}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v: %s", args, err, out)
			}
		}
		return dir
	}
	clean, dirty := initRepo("clean"), initRepo("dirty")
	if err := os.WriteFile(filepath.Join(dirty, "untracked"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(clean, ".git"))
	t.Setenv("GIT_WORK_TREE", clean)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(clean, ".git", "index"))
	if got := ProbeRepo(dirty); got.Error != "" || got.Branch != "dirty" || got.Clean {
		t.Fatalf("dirty repo probed from clean hook: %+v", got)
	}
}
