//go:build windows

package ui

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestOpenCommandHandsTheURLOverWhole(t *testing.T) {
	const raw = "http://127.0.0.1:8731/?tab=связь&x=1"

	name, args, err := openCommand(raw)
	if err != nil {
		t.Fatalf("openCommand: %v", err)
	}
	if !isSystem32Program(name, "rundll32.exe") {
		t.Errorf("command = %q, want rundll32.exe", name)
	}
	if len(args) != 2 || args[0] != "url.dll,FileProtocolHandler" {
		t.Fatalf("args = %q, want the FileProtocolHandler entry point", args)
	}
	// The URL must arrive as one argument. Splitting it, or routing it through
	// a shell, is how an ampersand turns into a second command.
	if args[1] != raw {
		t.Errorf("URL argument = %q, want %q", args[1], raw)
	}
}

func TestSystemOpenerRunsTheBrowserCommand(t *testing.T) {
	r := &fakeRunner{}
	o := &SystemOpener{runner: r}

	if err := o.Open(t.Context(), "http://127.0.0.1:8731/"); err != nil {
		t.Fatalf("Open: %v", err)
	}
	if r.runs != 1 {
		t.Fatalf("ran %d commands, want 1", r.runs)
	}
	if !isSystem32Program(r.name, "rundll32.exe") {
		t.Errorf("ran %q, want rundll32.exe", r.name)
	}
	if !slices.Contains(r.args, "http://127.0.0.1:8731/") {
		t.Errorf("args %q do not carry the URL", r.args)
	}
}

// isSystem32Program reports whether name is an absolute path to want, so that a
// bare name - which PATH would resolve - fails the check.
func isSystem32Program(name, want string) bool {
	return filepath.IsAbs(name) && strings.EqualFold(filepath.Base(name), want)
}

func TestSystemProgramsAreStartedByAbsolutePath(t *testing.T) {
	old := systemDirectory
	systemDirectory = func() (string, error) { return `C:\Fake\System32`, nil }
	t.Cleanup(func() { systemDirectory = old })

	open, _, err := openCommand("http://127.0.0.1:1/")
	if err != nil {
		t.Fatalf("openCommand: %v", err)
	}
	if want := `C:\Fake\System32\rundll32.exe`; open != want {
		t.Errorf("openCommand name = %q, want %q", open, want)
	}
	toast, _, err := toastCommand("x")
	if err != nil {
		t.Fatalf("toastCommand: %v", err)
	}
	if want := `C:\Fake\System32\WindowsPowerShell\v1.0\powershell.exe`; toast != want {
		t.Errorf("toastCommand name = %q, want %q", toast, want)
	}
}

func TestSystemProgramsFailWhenTheSystemDirectoryIsUnknown(t *testing.T) {
	old := systemDirectory
	boom := errors.New("no system directory")
	systemDirectory = func() (string, error) { return "", boom }
	t.Cleanup(func() { systemDirectory = old })

	if _, _, err := openCommand("http://127.0.0.1:1/"); !errors.Is(err, boom) {
		t.Errorf("openCommand error = %v, want it to wrap the cause", err)
	}
	if _, _, err := toastCommand("x"); !errors.Is(err, boom) {
		t.Errorf("toastCommand error = %v, want it to wrap the cause", err)
	}
}
