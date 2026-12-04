package tailscale

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// execRunner runs the real tailscale CLI. It resolves the executable once, on
// first use, so that constructing a Client touches no disk.
type execRunner struct {
	configured string

	// fallbacks lists the absolute paths tried when configured is missing. It is
	// a field so that a test can point it at a temp dir instead of at whatever
	// this machine has installed.
	fallbacks func() []string

	once     sync.Once
	resolved string
	resolveE error
}

func newExecRunner(path string) *execRunner {
	return &execRunner{configured: path, fallbacks: programFilesPaths}
}

// programFilesPaths are the other places an installer puts the CLI, built from
// the Program Files environment variables. A variable that is unset yields no
// candidate, so a machine without them falls through to the error.
func programFilesPaths() []string {
	var out []string
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if dir := os.Getenv(env); dir != "" {
			out = append(out, filepath.Join(dir, "Tailscale", "tailscale.exe"))
		}
	}
	return out
}

// resolve returns the executable to run: the configured path when it exists,
// otherwise the CLI under Program Files.
//
// There is deliberately no PATH lookup. A bare "tailscale" resolved through
// PATH lets anyone who can write to a directory ahead of the real install
// plant a program this tray application would then run; every candidate here
// is an absolute path.
//
// gosec reads r.configured as tainted because newExecRunner takes it as a
// parameter, and through it [WithExePath] is exported. Nothing outside this
// program ever supplies it: production builds one runner, in [New], from the
// compile-time constant [DefaultExePath], and WithExePath has no caller but
// the tests in this package. No configuration file, environment variable or
// API request reaches either.
func (r *execRunner) resolve() (string, error) {
	r.once.Do(func() {
		candidates := append([]string{r.configured}, r.fallbacks()...)
		for _, path := range candidates {
			//nolint:gosec // G703: configured path is a compile-time constant, see above.
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				r.resolved = path
				return
			}
		}
		r.resolveE = fmt.Errorf("tailscale CLI not found at %q nor under Program Files", r.configured)
	})
	return r.resolved, r.resolveE
}

// Run executes the CLI with the given arguments and collects both streams. A
// non-zero exit status is not an error here: it is reported in the result.
func (r *execRunner) Run(ctx context.Context, args ...string) (CommandResult, error) {
	exe, err := r.resolve()
	if err != nil {
		return CommandResult{}, err
	}

	// Every argument list this runner is ever handed is built in this package,
	// from literals plus two values that cannot carry a separator:
	//
	//   Run(ctx, "up", "--timeout="+budget.String())   budget is a Duration
	//   Run(ctx, "down")
	//   Run(ctx, "serve", "--bg", strconv.Itoa(port))  port is an int, 1..65535
	//   Run(ctx, "serve", "reset")
	//
	// The port is the only value a request can influence, it arrives as a JSON
	// number rather than a string, and it is range-checked three times on the
	// way down — httpapi.handleServe, app.Forwards.Serve and Client.Serve —
	// before strconv.Itoa renders it as digits. exec.CommandContext hands argv
	// to CreateProcess as a vector, so there is no shell to re-read any of it.
	//
	//nolint:gosec // G702/G204: argv is built here from literals and a bounded int.
	cmd := exec.CommandContext(ctx, exe, args...)
	hideConsole(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	res := CommandResult{Stdout: stdout.String(), Stderr: stderr.String()}

	var exitErr *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &exitErr):
		res.Code = exitErr.ExitCode()
	default:
		return res, fmt.Errorf("running %s: %w", filepath.Base(exe), runErr)
	}

	// A killed process reports an exit status, not the cancellation, so ask the
	// context what really happened.
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, fmt.Errorf("running %s: %w", filepath.Base(exe), ctxErr)
	}
	return res, nil
}

// cliMessage is the most useful one-line explanation a failed command gave,
// trimmed so an error stays readable. CLI diagnostics carry no secrets.
func cliMessage(res CommandResult) string {
	msg := strings.TrimSpace(res.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(res.Stdout)
	}
	if msg == "" {
		return "no output"
	}
	if i := strings.IndexAny(msg, "\r\n"); i >= 0 {
		msg = strings.TrimSpace(msg[:i])
	}
	const maxLen = 200
	if len(msg) > maxLen {
		msg = msg[:maxLen] + "…"
	}
	return msg
}
