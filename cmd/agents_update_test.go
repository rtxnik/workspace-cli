package cmd

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rtxnik/workspace-cli/internal/output"
)

// ws agents-update replaces its process with the script gh returned, so every
// run here is a child process; only a child can be replaced and still observed.

// agentsUpdateFixture is a fixture with bash and a fake gh on PATH. That gh
// logs its arguments, writes script to stdout and stderr to stderr, and exits
// with code.
func agentsUpdateFixture(t *testing.T, script, stderr string, code int) streamsFixture {
	t.Helper()
	fx := newStreamsFixture(t)
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bash, filepath.Join(fx.bin, "bash")); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"gh.stdout": script, "gh.stderr": stderr} {
		if err := os.WriteFile(filepath.Join(fx.home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gh := "#!/bin/sh\n" +
		`printf '%s\n' "$@" > "$HOME/gh.args"` + "\n" +
		`/bin/cat "$HOME/gh.stdout"` + "\n" +
		`/bin/cat "$HOME/gh.stderr" >&2` + "\n" +
		"exit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(filepath.Join(fx.bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	return fx
}

// TestAgentsUpdatePassesNames: the names reach the script as they were typed,
// in order, and no name is no argument. The script comes from stable alone.
func TestAgentsUpdatePassesNames(t *testing.T) {
	for _, c := range []struct {
		name  string
		names []string
		want  string
	}{
		{"none", nil, "agents-update 0\n"},
		{"two, not sorted", []string{"web", "api"}, "agents-update 2\n<web>\n<api>\n"},
		{"names the shell would split or expand", []string{"two words", "$HOME", "*", ""}, "agents-update 4\n<two words>\n<$HOME>\n<*>\n<>\n"},
		{"a dash after --", []string{"--", "-x"}, "agents-update 1\n<-x>\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := agentsUpdateFixture(t, `echo "$0 $#"; for a in "$@"; do echo "<$a>"; done`, "", 0)
			code, stdout, stderr := runStreamsChild(t, fx, streamsRow{name: c.name, args: append([]string{"agents-update"}, c.names...)})
			if code != 0 || stdout != c.want || stderr != "" {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit 0, stdout %q, no stderr", code, stdout, stderr, c.want)
			}
			ghArgs, err := os.ReadFile(filepath.Join(fx.home, "gh.args"))
			if want := "api\n-H\nAccept: application/vnd.github.raw\nrepos/rtxnik/ai-agents-infra/contents/scripts/update-all.sh?ref=stable\n"; err != nil || string(ghArgs) != want {
				t.Errorf("gh was called with %q (%v); want %q", ghArgs, err, want)
			}
		})
	}
}

// TestAgentsUpdateRunsNothingWithoutTheWholeScript: a download that failed,
// at once or halfway, or that is empty runs nothing, shows gh's error and
// exits 2. Each script would leave the file "ran"; the first row is the
// control, whose whole script does.
func TestAgentsUpdateRunsNothingWithoutTheWholeScript(t *testing.T) {
	const script = `: > "$HOME/ran"` + "\n"
	for _, c := range []struct {
		name, stdout, stderr string
		ghCode, code         int
		ran                  bool
		want                 string // on stderr
	}{
		{"the whole script", script, "", 0, 0, true, ""},
		{"gh fails at once", "", "gh: Not Found (HTTP 404)\n", 1, 2, false, "gh: Not Found (HTTP 404)"},
		{"gh fails with no word", "", "", 4, 2, false, "exit status 4"},
		{"gh fails halfway", script + "echo hal", "unexpected EOF\n", 1, 2, false, "unexpected EOF"},
		{"nothing", "", "", 0, 2, false, "empty script"},
		{"blank lines alone", " \n\n", "", 0, 2, false, "empty script"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx := agentsUpdateFixture(t, c.stdout, c.stderr, c.ghCode)
			code, stdout, stderr := runStreamsChild(t, fx, streamsRow{name: c.name, args: []string{"agents-update"}})
			if code != c.code || stdout != "" || !strings.Contains(stderr, c.want) || c.want == "" && stderr != "" {
				t.Errorf("exit %d, stdout %q, stderr\n%s\nwant exit %d, no stdout, stderr with %q", code, stdout, stderr, c.code, c.want)
			}
			if _, err := os.Stat(filepath.Join(fx.home, "ran")); (err == nil) != c.ran {
				t.Errorf("the script ran = %t; want %t", err == nil, c.ran)
			}
		})
	}
}

// TestAgentsUpdateWithoutGh: ws itself names the missing gh; the script
// reports the other programs.
func TestAgentsUpdateWithoutGh(t *testing.T) {
	code, stdout, stderr := runStreamsChild(t, newStreamsFixture(t), streamsRow{name: "no gh", args: []string{"agents-update"}})
	if code != 2 || stdout != "" || !strings.Contains(stderr, "gh not found") || !strings.Contains(stderr, "gh auth login") {
		t.Errorf("exit %d, stdout %q, stderr\n%s\nwant exit 2, no stdout, stderr naming gh and its sign-in", code, stdout, stderr)
	}
}

// TestAgentsUpdateDownloadHasADeadline: a gh that hangs ends as a failed
// download, whatever it has already written.
func TestAgentsUpdateDownloadHasADeadline(t *testing.T) {
	fx := agentsUpdateFixture(t, "", "", 0)
	if err := os.WriteFile(filepath.Join(fx.bin, "gh"), []byte("#!/bin/sh\necho 'echo partial'\nexec /bin/sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fx.bin)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	script, err := downloadAgentsUpdate(ctx)
	p, _ := output.ProblemOf(err)
	if _, code := run(err); script != "" || code != 2 || p.Cause != "gh did not finish in time" {
		t.Errorf("downloadAgentsUpdate = (%q, %v), exit %d, cause %q; want no script, exit 2 and the timeout as the cause", script, err, code, p.Cause)
	}
}

// TestAgentsUpdateWithoutBash: a script that cannot be started is an exit 2,
// not the 1 that says a workspace needs a look.
func TestAgentsUpdateWithoutBash(t *testing.T) {
	fx := agentsUpdateFixture(t, "echo ran", "", 0)
	if err := os.Remove(filepath.Join(fx.bin, "bash")); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runStreamsChild(t, fx, streamsRow{name: "no bash", args: []string{"agents-update"}})
	if code != 2 || stdout != "" || !strings.Contains(stderr, "could not be started") || !strings.Contains(stderr, "bash") {
		t.Errorf("exit %d, stdout %q, stderr\n%s\nwant exit 2, no stdout, stderr naming bash", code, stdout, stderr)
	}
}

// TestAgentsUpdateExitsAsTheScript: the script's exit code is the command's,
// with nothing added on stderr.
func TestAgentsUpdateExitsAsTheScript(t *testing.T) {
	for _, want := range []int{0, 1, 2, 130} {
		t.Run(strconv.Itoa(want), func(t *testing.T) {
			fx := agentsUpdateFixture(t, "echo summary; echo note >&2; exit "+strconv.Itoa(want), "", 0)
			code, stdout, stderr := runStreamsChild(t, fx, streamsRow{name: "exit", args: []string{"agents-update"}})
			if code != want || stdout != "summary\n" || stderr != "note\n" {
				t.Errorf("exit %d, stdout %q, stderr %q; want exit %d and the script's own output", code, stdout, stderr, want)
			}
		})
	}
}

// TestAgentsUpdateShowsAnUnfinishedLine: the name the script prints with no
// newline is readable while the script still runs. The script waits for a
// line on stdin, which the test sends only after it has read the name.
func TestAgentsUpdateShowsAnUnfinishedLine(t *testing.T) {
	const name = "ai-agents-infra "
	fx := agentsUpdateFixture(t, "printf '"+name+"'; read -r answer; echo \"$answer\"", "", 0)
	argv, err := json.Marshal([]string{"agents-update"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestExecuteChildProcess$")
	cmd.Env = []string{executeChildEnv + "=1", executeArgsEnv + "=" + string(argv), "PATH=" + fx.bin, "HOME=" + fx.home, "TMPDIR=" + os.TempDir()}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(name))
	if n, err := io.ReadFull(stdout, got); err != nil || string(got) != name {
		t.Errorf("while the script ran, stdout held %q (%v); want %q", got[:n], err, name)
	}
	if _, err := io.WriteString(stdin, "updated\n"); err != nil {
		t.Error(err)
	}
	rest, err := io.ReadAll(stdout)
	if err != nil || string(rest) != "updated\n" {
		t.Errorf("then stdout held %q (%v); want %q", rest, err, "updated\n")
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("the run ended with %v; want exit 0", err)
	}
}

// TestAgentsUpdateCompletesNames: Tab offers the names ws stop offers, for
// the second name as for the first.
func TestAgentsUpdateCompletesNames(t *testing.T) {
	fx := newStreamsFixture(t)
	complete := func(args ...string) []string {
		t.Helper()
		code, stdout, stderr := runStreamsChild(t, fx, streamsRow{name: "complete", args: append([]string{"__complete"}, args...)})
		if code != 0 {
			t.Fatalf("__complete %q: exit %d, stderr\n%s", args, code, stderr)
		}
		return strings.Split(stdout, "\n")
	}
	want := complete("stop", "")
	if !slices.Contains(want, "api") {
		t.Fatalf("ws stop offers %q; want the fixture's workspaces", want)
	}
	for _, args := range [][]string{{"agents-update", ""}, {"agents-update", "api", ""}} {
		if got := complete(args...); !slices.Equal(got, want) {
			t.Errorf("%q offers %q; want %q", args, got, want)
		}
	}
}
