package httpapi

import (
	"errors"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/pinnnthreetriples/link-monitor/internal/app"
	"github.com/pinnnthreetriples/link-monitor/internal/core/clipshare"
)

// clipImageReadTimeout is how long one image body may take to arrive. A PNG of
// the largest size the peer sends is a few megabytes through an SSH tunnel, so a
// minute is generous; it exists so a client that announces a body and stops
// sending cannot hold the single slot below until the connection dies.
const clipImageReadTimeout = 60 * time.Second

func (s *server) handleClipImage(w http.ResponseWriter, r *http.Request) {
	receiver, ok := s.deps.Clip.(interface{ ReceiveImage([]byte) error })
	if !ok || !s.deps.Clip.On() {
		writeError(w, http.StatusServiceUnavailable, msgClipIsOff)
		return
	}
	if r.Header.Get("Content-Type") != "image/png" {
		writeError(w, http.StatusUnsupportedMediaType, "Ожидается изображение PNG.")
		return
	}
	select {
	case s.imageSlot <- struct{}{}:
		defer func() { <-s.imageSlot }()
	default:
		writeError(w, http.StatusTooManyRequests, "Предыдущее изображение ещё принимается.")
		return
	}
	body, ok := s.readImageBody(w, r)
	defer clipshare.Zero(body)
	if !ok {
		return
	}
	switch err := receiver.ReceiveImage(body); {
	case err == nil:
		writeJSON(w, http.StatusOK, okMessage{OK: true, Message: msgClipReceived})
	case errors.Is(err, app.ErrClipOff), errors.Is(err, app.ErrClipUnavailable):
		writeError(w, http.StatusServiceUnavailable, msgClipIsOff)
	case errors.Is(err, app.ErrClipTooBig):
		writeError(w, http.StatusRequestEntityTooLarge, msgClipArrivedTooBig)
	default:
		writeError(w, http.StatusBadRequest, "Изображение повреждено или формат не поддерживается.")
	}
}

// readImageBody reads the PNG within the route's time and size limits. It
// reports whether it succeeded, having already answered the client when not.
func (s *server) readImageBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	// No server-wide read timeout is set (the upload route needs minutes), so
	// this route bounds its own body. A writer that cannot take a deadline — a
	// test recorder — has no socket to stall, so ErrNotSupported is not a fault.
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(s.imageTimeout)); err != nil &&
		!errors.Is(err, http.ErrNotSupported) {
		writeError(w, http.StatusInternalServerError, msgClipArrivedStalled)
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, clipshare.MaxImageBytes)
	body, err := io.ReadAll(r.Body)
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		writeError(w, http.StatusRequestTimeout, msgClipArrivedStalled)
		return body, false
	case err != nil:
		writeError(w, http.StatusRequestEntityTooLarge, msgClipArrivedTooBig)
		return body, false
	}
	return body, true
}
