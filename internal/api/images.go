package api

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cmrigney/sbx-projects/internal/agent"
	"github.com/cmrigney/sbx-projects/internal/core"
)

// image serves an image the agent's last reply names, read out of the
// sandbox. Only paths in that reply are served, and only image types, so
// this can't be used to read the sandbox's other files.
func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("path")
	tag := requestTag(r.Header.Get("If-None-Match"))
	ctype := agent.ImageType(p)
	if ctype == "" {
		writeErr(w, fail(http.StatusNotFound, "That isn't an image"))
		return
	}
	timeout, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	var read func(ctx context.Context) (agent.Image, error)
	var ctx context.Context
	var done func()
	var name string
	err := s.withSandbox(r, func(it item) error {
		if it.probe == nil || it.probe.Recap == nil || !slices.Contains(agent.ReplyImages(it.probe.Recap.Text), p) {
			return fail(http.StatusNotFound, "The last reply doesn't show that image")
		}
		var err error
		read, err = s.Monitor.svc.ReadImage(it.rec, it.running(), p, tag)
		if errors.Is(err, core.ErrNeedsStart) {
			return fail(http.StatusConflict, "Resume the sandbox to see its images")
		}
		if err != nil {
			return err
		}
		// Registered under the same lock as the running check, so a stop
		// either refuses this read or waits for it.
		name = it.rec.Name
		ctx, done, err = s.Monitor.startRead(timeout, name)
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	img, err := read(ctx)
	// Checked before done, which cancels ctx itself.
	stopped := ctx.Err() != nil && timeout.Err() == nil
	done()
	switch {
	case err != nil && stopped:
		// A stop cancelled the read.
		writeErr(w, errStopping(name))
		return
	case errors.Is(err, agent.ErrNoImage):
		writeErr(w, fail(http.StatusNotFound, "The image isn't in the sandbox anymore"))
		return
	case errors.Is(err, agent.ErrLargeImage):
		writeErr(w, fail(http.StatusRequestEntityTooLarge, "The image is too large to show. It's over %d MB", agent.MaxImage>>20))
		return
	case err != nil:
		writeErr(w, fail(http.StatusBadGateway, "Could not read the image: %s", err))
		return
	}

	h := w.Header()
	h.Set("ETag", `"`+img.Tag+`"`)
	// Kept, but checked with the sandbox each time it's shown, as an agent
	// often writes a new screenshot over the old one.
	h.Set("Cache-Control", "private, no-cache")
	if img.Same {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeImage(w, ctype, safeName(path.Base(p)), img.Data)
}

// writeImage serves data as the image it claims to be and nothing else.
// Opened on its own it can't run script, though the types allowed can't
// anyway.
func writeImage(w http.ResponseWriter, ctype, name string, data []byte) {
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Content-Disposition", mime.FormatMediaType("inline", map[string]string{"filename": name}))
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// requestTag is the tag in an If-None-Match header that names one, as the
// image's ETag gave it.
func requestTag(header string) string {
	t := strings.TrimPrefix(strings.TrimSpace(header), "W/")
	t = strings.Trim(t, `"`)
	if !agent.ValidTag(t) {
		return ""
	}
	return t
}
