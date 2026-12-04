package httpapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/pinnnthreetriples/link-monitor/internal/app"
)

func TestCheckSendPathAcceptsOnlyAFileOnALocalDrive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{`C:\Users\pnj\отчёт.pdf`, true},
		{`d:\a.bin`, true},
		{`C:/Users/pnj/a.txt`, true},
		{`\\server\share\secret.docx`, false},
		{`\\192.0.2.7\c$\Windows\win.ini`, false},
		{`//server/share/secret.docx`, false},
		{`\\?\C:\Users\pnj\a.txt`, false},
		{`\\?\UNC\server\share\a.txt`, false},
		{`\\.\PhysicalDrive0`, false},
		{`\??\C:\a.txt`, false},
		{`/server/share/a.txt`, false},
		{`\Windows\win.ini`, false},
		{`C:win.ini`, false},
		{`a.txt`, false},
		{`..\a.txt`, false},
		{`C:`, false},
		{`C:\a.txt:hidden`, false},
		{`C:\a*.txt`, false},
		{"C:\\a\x00.txt", false},
		{``, false},
	} {
		if got := CheckSendPath(tc.path) == nil; got != tc.ok {
			t.Errorf("CheckSendPath(%q) accepted = %t, want %t", tc.path, got, tc.ok)
		}
	}
}

func TestFilesSendRefusesWhatIsNotALocalAbsolutePathBeforeSending(t *testing.T) {
	t.Parallel()

	files := &fakeFiles{}
	h := newAPI(Deps{Files: files, DefaultPeer: "peer"})

	for _, path := range []string{`\\attacker\share\x`, `\\?\C:\a.txt`, `//attacker/x`, `relative.txt`} {
		body, err := json.Marshal(map[string]string{"path": path})
		if err != nil {
			t.Fatal(err)
		}
		rec := do(t, h, http.MethodPost, "/api/files/send", string(body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("path %q = %d, want 400: %s", path, rec.Code, rec.Body)
		}
		var got okMessage
		decode(t, rec, &got)
		if got.OK || !isRussian(got.Message) {
			t.Errorf("path %q answered %+v, want a Russian refusal", path, got)
		}
	}
	if files.sentPath != "" {
		t.Errorf("a refused path still reached Files.Send(%q)", files.sentPath)
	}
}

func TestFilesSendOnlyGoesToAPeerTheTailnetLists(t *testing.T) {
	t.Parallel()

	known := &fakePeers{peers: []app.Peer{
		{Name: "win-sttm11d02rd", Addr: "100.127.188.87"},
		{Name: "iphone181", Addr: "100.64.6.3"},
	}}
	for _, tc := range []struct {
		name  string
		deps  Deps
		peer  string
		want  int
		wants string
	}{
		{
			"the configured peer needs no listing",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: &fakePeers{err: errBoom}},
			"", http.StatusOK, "win-sttm11d02rd",
		},
		{
			"another listed peer",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: known},
			"iphone181", http.StatusOK, "iphone181",
		},
		{
			"a listed address",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: known},
			"100.64.6.3", http.StatusOK, "100.64.6.3",
		},
		{
			"the name is not case sensitive",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: known},
			"IPHONE181", http.StatusOK, "IPHONE181",
		},
		{
			"a machine the tailnet does not list",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: known},
			"evil.example", http.StatusBadRequest, "",
		},
		{
			"the listing failed, so only the configured peer is safe",
			Deps{DefaultPeer: "win-sttm11d02rd", Peers: &fakePeers{err: errBoom}},
			"iphone181", http.StatusBadRequest, "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := &fakeFiles{}
			tc.deps.Files = files
			body, err := json.Marshal(map[string]string{"path": `C:\a.bin`, "peer": tc.peer})
			if err != nil {
				t.Fatal(err)
			}
			rec := do(t, newAPI(tc.deps), http.MethodPost, "/api/files/send", string(body))
			if rec.Code != tc.want || files.sentPeer != tc.wants {
				t.Errorf("peer %q = %d (sent to %q), want %d (sent to %q): %s",
					tc.peer, rec.Code, files.sentPeer, tc.want, tc.wants, rec.Body)
			}
		})
	}
}
