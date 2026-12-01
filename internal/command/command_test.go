package command //nolint:testpackage // Exercises the internal command constructor with buffered I/O.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

func TestCommandHelpAndUsage(t *testing.T) {
	t.Parallel()

	const botCommand = "bot"

	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{name: "root help", args: []string{"--help"}, want: "COMMANDS"},
		{name: "help topic", args: []string{"help", botCommand}, want: "Bot commands"},
		{name: "completion", args: []string{"shell-completion", "bash"}, want: "complete"},
		{name: "version", args: []string{"--version"}, want: "tidalgram version"},
		{name: "unknown command", args: []string{botCommand, "typo"}, want: ""},
		{name: "unknown shell", args: []string{"shell-completion", "typo"}, want: ""},
		{name: "unknown flag", args: []string{botCommand, "run", "--typo"}, want: ""},
		{name: "extra argument", args: []string{"telegram", "login", "extra"}, want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer
			cmd := newCommand()
			cmd.Writer, cmd.ErrWriter = &stdout, &stderr
			err := cmd.Run(t.Context(), append([]string{"tidalgram"}, tt.args...))
			if tt.want != "" {
				hasExpectedHelp := strings.Contains(stdout.String(), tt.want)
				if err != nil || !hasExpectedHelp || stderr.Len() != 0 {
					t.Fatalf(
						"got error %v, stdout %q, stderr %q",
						err,
						&stdout,
						&stderr,
					)
				}

				return
			}

			code, ok := errors.AsType[cli.ExitCoder](err)
			isUsageError := ok && code.ExitCode() == exitUsage
			hasOutput := stdout.Len() != 0 || stderr.Len() != 0
			if !isUsageError || hasOutput {
				t.Fatalf(
					"got error %v, stdout %q, stderr %q",
					err,
					&stdout,
					&stderr,
				)
			}
		})
	}
}

func TestCommandConfigFlagOverridesEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TIDALGRAM_CONFIG", filepath.Join(dir, "missing.yaml"))
	path := filepath.Join(dir, "telegram.yaml")
	err := os.WriteFile(path, []byte("telegram:\n  app_id: 1\n  app_hash: test\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	cmd := newCommand()
	cmd.Writer, cmd.ErrWriter = &out, &out

	err = cmd.Run(t.Context(), []string{"tidalgram", "telegram", "login", "--config", path})
	if err == nil || !strings.Contains(err.Error(), "login requires a terminal") {
		t.Fatalf("expected login to reach the terminal check, got %v", err)
	}
}
