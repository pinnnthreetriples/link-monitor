package httpapi

import (
	"errors"
	"strings"
)

// errNotLocalFile says a path is not an absolute path on a local drive.
var errNotLocalFile = errors.New("not an absolute path on a local drive")

// CheckSendPath accepts only a path of the form X:\... or X:/... and refuses
// everything else with an error that carries no part of the path.
//
// Refused on purpose: a UNC path (\\server\share\..., which makes Windows
// authenticate to that server with this user's credentials, handing over a
// hash), a device or long-path prefix (\\?\, \\.\, \??\), a path with a stream
// or drive marker anywhere but the second character, and anything relative.
// Any process that reaches this API can choose the path, so it is held to what
// the file picker and Explorer produce for a file on a drive of this machine.
//
// The Explorer verb is the one legitimate caller that can hold a UNC path — a
// file on a network share. It is this user's own process, so it sends such a
// file itself instead of asking the running instance to (see cmd/linkmon).
func CheckSendPath(path string) error {
	if len(path) < 3 || !isDriveLetter(path[0]) || path[1] != ':' || (path[2] != '\\' && path[2] != '/') {
		return errNotLocalFile
	}
	if strings.ContainsAny(path[2:], ":*?\"<>|\x00") {
		return errNotLocalFile
	}
	return nil
}

func isDriveLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
