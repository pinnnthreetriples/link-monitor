//go:build windows

package ui

// toastCommand returns the command that runs one toast script.
//
// -NoProfile keeps a user's profile from slowing the toast down or failing it,
// -NonInteractive makes sure nothing can wait for input nobody will give, and
// -WindowStyle Hidden keeps a console from flashing over whatever the user is
// doing.
func toastCommand(script string) (name string, args []string, err error) {
	name, err = system32Path("WindowsPowerShell", "v1.0", "powershell.exe")
	if err != nil {
		return "", nil, err
	}
	return name, []string{
		"-NoProfile",
		"-NonInteractive",
		"-WindowStyle", "Hidden",
		"-EncodedCommand", encodePowerShellCommand(script),
	}, nil
}
