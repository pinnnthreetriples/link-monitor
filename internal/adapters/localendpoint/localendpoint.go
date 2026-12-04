// Package localendpoint publishes where this program's loopback interface can
// be reached, so that a second copy of the exe can find the instance that is
// already running.
//
// The UI and the API listen on 127.0.0.1 with whatever port the operating
// system handed out (`-listen 127.0.0.1:0`), so nothing outside the process
// knows the address. Two features need it — the Explorer verb «Отправить на
// ПК», which hands a file to the running instance instead of starting a rival
// transfer, and the shared clipboard that comes next — so rather than let each
// invent its own rendezvous, the instance writes one small record and
// everything else reads it.
//
// # Why a reader may not believe the record on sight
//
// A file outlives the process that wrote it. The instance can be killed, the
// machine can lose power, and by the time somebody reads the record the port
// named in it may belong to an entirely unrelated program: loopback ports are
// recycled constantly. Handing a local file path to whatever answers there
// would be a disclosure and a silent no-op at once.
//
// So the record names the process as well as the port, and a reader believes it
// only once the operating system confirms that exact process is still running:
// the process id, the full path of its image, and its creation time, which
// Windows reports to the 100-nanosecond tick. A pid on its own proves nothing —
// Windows reuses pids within minutes — but a pid whose live process was created
// at the recorded instant is the process that wrote the record, and that
// process has held the listener since it published. A confirmed record
// therefore cannot point at a recycled port: for the port to have been
// recycled, the instance holding it must have gone, and then there is no
// process left for the confirmation to match.
//
// This is proof of process identity, and it answers a different question from
// the token below: the reader needs to know that the listener is this program,
// which is what the operating system is asked here. Whether the *caller* may use
// the API is the token's job.
//
// # The token, and why the file is protected
//
// The loopback port is reachable by every account on the machine, so the API
// requires a per-run secret in a header (see internal/app/httpapi). The record
// is how the legitimate callers learn it: the Explorer verb reads the file, and
// the peer's instance reads it over SSH, as this user. The file is written with
// a protected DACL naming only its owner, SYSTEM and the Administrators group,
// so another local account that can reach the port cannot read the token — which
// is what makes the token worth having. On other platforms the mode is 0600.
//
// Apart from the token, the record holds a loopback URL, this process's own pid,
// the path of the exe and the moment it started, none of which is sensitive. No
// key material, key path, auth key or file content is in here, and nothing of
// that kind ever should be.
package localendpoint

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Version is the record's schema version. A reader refuses a version it does
// not know rather than guessing at fields that may have moved.
//
// Version 2 added Token. A version 1 record is refused, not read without one:
// the API behind it now answers 401 to a request with no token, so a reader
// that accepted the old record would only fail later and less clearly. Both
// machines are updated together; see Record.Token.
const Version = 2

// TokenHeader is the request header the record's Token is sent in. The API
// (internal/app/httpapi) names the same header; a test on each side pins the
// spelling, because an adapter may not import the app layer to share a constant.
const TokenHeader = "X-LinkMonitor-Token"

// dirName and fileName are where the record lives under %LOCALAPPDATA%.
const (
	dirName  = "LinkMonitor"
	fileName = "endpoint.json"
)

// Record is what one running instance says about itself.
//
// Every field is part of the proof rather than decoration. BaseURL is the
// address to talk to; PID, Exe and StartedAt together identify the process
// answering there, which is what makes a leftover record detectable. See the
// package comment for why none of it is sensitive.
type Record struct {
	Version int    `json:"version"`
	BaseURL string `json:"baseURL"`
	PID     int    `json:"pid"`
	// Exe is the full path of the running image, as Windows reports it.
	Exe string `json:"exe"`
	// StartedAt is the process creation time the operating system recorded, not
	// the moment this record was written. It is the field that makes a reused
	// pid detectable, so it must come from the same source the reader will ask.
	StartedAt time.Time `json:"startedAt"`
	// Token is this run's API secret: the value every request to BaseURL must
	// carry in the X-LinkMonitor-Token header. It is what stops another account
	// on this machine — one that can reach the loopback port and read the process
	// list, but not this user's profile — from driving the API. The file is
	// therefore written with a DACL that names only its owner, SYSTEM and the
	// Administrators group (see store_windows.go), and the token is never logged:
	// Record's String and LogValue leave it out.
	Token string `json:"token"`
}

// String renders the record for a message, without the token. A %v or %+v of a
// Record is the easiest way to leak a secret into a log by accident.
func (rec Record) String() string {
	return fmt.Sprintf("{version %d, %s, pid %d, exe %s, started %s}",
		rec.Version, rec.BaseURL, rec.PID, rec.Exe, format(rec.StartedAt))
}

// LogValue keeps the token out of structured logs, which would otherwise encode
// the exported fields one by one.
func (rec Record) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Int("version", rec.Version),
		slog.String("baseURL", rec.BaseURL),
		slog.Int("pid", rec.PID),
		slog.String("exe", rec.Exe),
	)
}

var (
	// ErrNoRecord means nothing has been published: no instance is running, or
	// one is running that is too old to publish.
	ErrNoRecord = errors.New("no endpoint record was published")

	// ErrStale means a record was found and refused. Something wrote it, but
	// the process it names is not the process running now — it exited, or its
	// pid has since been handed to something else.
	ErrStale = errors.New("the endpoint record does not describe a live instance")

	// errNoLocalAppData reports that the directory the record lives in cannot
	// be named, which on Windows means the environment has been tampered with.
	errNoLocalAppData = errors.New("%LOCALAPPDATA% is not set")
)

// NotRunning reports whether err means there is no instance to hand work to.
// It is the one question most callers have: an absent record and a refused one
// both mean "do the job yourself".
func NotRunning(err error) bool {
	return errors.Is(err, ErrNoRecord) || errors.Is(err, ErrStale)
}

// Path reports the file the record is published to. It is exported so the
// wiring can name the file in a log line, and so a person can go and read it.
func Path() (string, error) {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return "", fmt.Errorf("locating the endpoint record: %w", errNoLocalAppData)
	}
	return filepath.Join(base, dirName, fileName), nil
}

// process is what the operating system knows about a process, as the staleness
// check needs it. It is a seam so the decision can be tested against a process
// that never existed, one that has exited and one whose pid was reused, none of
// which can be arranged for real inside a test.
type process interface {
	// info returns the full image path and the creation time of pid. Any error
	// means the same thing to this package: there is no such process for a
	// record to be confirmed against.
	info(pid int) (exe string, startedAt time.Time, err error)
}

// deps are the two seams this package stands on.
type deps struct {
	files   files
	process process
}

func realDeps() deps { return deps{files: osFiles{}, process: osProcess{}} }

// Publish writes this process's endpoint record and returns the function that
// removes it, which the caller must run on the way out. Removing twice is
// harmless, and a record left behind by a killed process is refused by [Find]
// rather than believed — but leaving one behind still costs the next reader a
// pointless check, so shutdown should tidy up.
func Publish(baseURL, token string) (remove func() error, err error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	return publish(realDeps(), path, os.Getpid(), baseURL, token)
}

// publish is [Publish] with the seams and the location injected.
//
// The process's own identity is read back from the operating system rather than
// assembled from os.Executable() and time.Now(): the reader will ask the
// operating system, so the writer has to record what the operating system says,
// or the two would be comparing a path Go resolved against a path Windows
// reports.
func publish(d deps, path string, pid int, baseURL, token string) (func() error, error) {
	exe, startedAt, err := d.process.info(pid)
	if err != nil {
		return nil, fmt.Errorf("publishing the endpoint record: %w", err)
	}

	rec := Record{
		Version: Version, BaseURL: baseURL, PID: pid, Exe: exe,
		StartedAt: startedAt.UTC(), Token: token,
	}
	if err := validate(rec); err != nil {
		return nil, fmt.Errorf("publishing the endpoint record: %w", err)
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("publishing the endpoint record: encoding it: %w", err)
	}

	if err := d.files.mkdirAll(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("publishing the endpoint record: %w", err)
	}
	if err := d.files.writeFile(path, append(data, '\n')); err != nil {
		return nil, fmt.Errorf("publishing the endpoint record: %w", err)
	}
	return remover(d, path), nil
}

// remover deletes the record exactly once and gives every later call the same
// answer, so a shutdown path that runs twice neither fails nor reports twice.
func remover(d deps, path string) func() error {
	var (
		once sync.Once
		err  error
	)
	return func() error {
		once.Do(func() {
			if removeErr := d.files.remove(path); removeErr != nil {
				err = fmt.Errorf("removing the endpoint record: %w", removeErr)
			}
		})
		return err
	}
}

// Find returns the record of the instance running now.
//
// It returns [ErrNoRecord] when nothing has been published and [ErrStale] when
// a record was found and refused; [NotRunning] answers both at once. Any other
// error is a real failure — an unreadable directory, a tampered environment —
// and is worth reporting rather than treating as "nothing is running".
func Find() (Record, error) {
	path, err := Path()
	if err != nil {
		return Record{}, err
	}
	return find(realDeps(), path)
}

// find is [Find] with the seams and the location injected.
func find(d deps, path string) (Record, error) {
	data, err := d.files.readFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Record{}, fmt.Errorf("looking for a running instance in %s: %w", path, ErrNoRecord)
	case err != nil:
		return Record{}, fmt.Errorf("looking for a running instance: %w", err)
	}

	// Parse and Confirm are the same two steps a reader of the *peer's* record
	// takes over SSH — see remote.go. They are shared rather than repeated so
	// that the local reader and the remote one cannot come to hold the record
	// to different standards.
	rec, err := Parse(data)
	if err != nil {
		return Record{}, fmt.Errorf("reading %s: %w", path, err)
	}

	exe, startedAt, err := d.process.info(rec.PID)
	if err != nil {
		return Record{}, fmt.Errorf("confirming %s: %w: %w", path, err, ErrStale)
	}
	if err := rec.Confirm(exe, startedAt); err != nil {
		return Record{}, fmt.Errorf("confirming %s: %w", path, err)
	}
	return rec, nil
}
