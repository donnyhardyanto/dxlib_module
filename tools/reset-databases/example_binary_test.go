package resetdatabases

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildExample builds internal/example, the smallest project part, into a folder of its own.
func buildExample(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a binary; not in -short")
	}
	bin := filepath.Join(t.TempDir(), "example-reset")
	cmd := exec.Command("go", "build", "-o", bin, "./internal/example")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./internal/example: %v\n%s", err, out)
	}
	return bin
}

// runIn runs the binary with an empty working folder and only the given environment beside PATH and HOME.
func runIn(t *testing.T, bin, dir string, env []string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
	cmd.Stdin = strings.NewReader("")
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatalf("running %s %v: %v", bin, args, err)
	}
	return o.String(), e.String(), code
}

func TestExampleBinaryFromAnEmptyFolder(t *testing.T) {
	bin := buildExample(t)

	// --version: everything it reports comes from the binary itself.
	dir := t.TempDir()
	out, errOut, code := runIn(t, bin, dir, nil, "--version")
	if code != exitDone {
		t.Fatalf("--version exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	for _, want := range []string{"release example 1.0.0", "seed version 1, 1 embedded seed files, sha256 ", "migrations: app: 1, last 0001_items"} {
		if !strings.Contains(out, want) {
			t.Errorf("--version printed %q, without %q", out, want)
		}
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("--version left %d files in the working folder", len(left))
	}

	// No environment set counts as production: a skipped confirmation is refused before any connection
	// (no database settings exist here at all), the alarm hears it and the audit file is the only file made.
	dir = t.TempDir()
	out, errOut, code = runIn(t, bin, dir, nil, "--skip-confirmation")
	if code != exitFailed {
		t.Fatalf("--skip-confirmation exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
	}
	if !strings.Contains(out, "REFUSED") {
		t.Errorf("stdout has no REFUSED line: %s", out)
	}
	if !strings.Contains(errOut, `"kind":"`+WarnSkipRefused+`"`) {
		t.Errorf("the alarm (stderr) did not hear %s: %s", WarnSkipRefused, errOut)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 1 || left[0].Name() != "example-audit.jsonl" {
		var names []string
		for _, f := range left {
			names = append(names, f.Name())
		}
		t.Fatalf("working folder holds %q, want only example-audit.jsonl", names)
	}
	audit, _ := os.ReadFile(filepath.Join(dir, "example-audit.jsonl"))
	if !strings.Contains(string(audit), `"refused"`) {
		t.Errorf("audit file has no refused event: %s", audit)
	}
}
