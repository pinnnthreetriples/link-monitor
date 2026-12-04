package localendpoint

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// The token is a secret, and a Record is passed around and logged by value. No
// ordinary way of printing one may reveal it.
func TestARecordNeverPrintsItsToken(t *testing.T) {
	t.Parallel()

	rec := good()

	for name, got := range map[string]string{
		"%v":  fmt.Sprintf("%v", rec),
		"%+v": fmt.Sprintf("%+v", rec),
		"%s":  fmt.Sprintf("%s", rec), //nolint:gocritic,staticcheck // S1025: the verb is the point of the test
		"*":   fmt.Sprintf("%v", &rec),
	} {
		if strings.Contains(got, rec.Token) {
			t.Errorf("formatting a Record with %s printed its token: %s", name, got)
		}
	}

	for name, handler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		var out bytes.Buffer
		slog.New(handler(&out)).Info("a record", "rec", rec)
		if strings.Contains(out.String(), rec.Token) {
			t.Errorf("the %s log handler printed the token: %s", name, out.String())
		}
		if !strings.Contains(out.String(), "52341") {
			t.Errorf("the %s log line lost the address: %s", name, out.String())
		}
	}
}
