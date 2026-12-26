package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cmrigney/sbx-projects/internal/assistant"
)

// chatRoutes adds the assistant's endpoints. Changes are answered with 202,
// and what comes of them arrives on the event stream.
func (s *Server) chatRoutes(auth func(string, http.HandlerFunc)) {
	with := func(h func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if s.Chat == nil {
				writeErr(w, fail(http.StatusNotFound, "This server has no assistant"))
				return
			}
			if err := h(w, r); err != nil {
				writeErr(w, err)
			}
		}
	}
	accept := func(w http.ResponseWriter, err error) error {
		switch err {
		case nil:
			writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
			return nil
		case assistant.ErrEmpty, assistant.ErrLimit:
			return fail(http.StatusBadRequest, "%s", err)
		}
		return err
	}
	auth("GET /v1/assistant", with(func(w http.ResponseWriter, r *http.Request) error {
		writeJSON(w, http.StatusOK, s.Chat.Snapshot())
		return nil
	}))
	auth("GET /v1/assistant/events", with(s.chatEvents))
	auth("GET /v1/assistant/images/{id}", with(func(w http.ResponseWriter, r *http.Request) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			return fail(http.StatusNotFound, "%s", assistant.ErrNoImage)
		}
		ctype, data, err := s.Chat.Image(id)
		if errors.Is(err, assistant.ErrNoImage) {
			return fail(http.StatusNotFound, "%s", err)
		}
		if err != nil {
			return err
		}
		// Browsers may keep it, as an ID always means the same picture.
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		writeImage(w, ctype, fmt.Sprintf("picture-%d.%s", id, strings.TrimPrefix(ctype, "image/")), data)
		return nil
	}))
	auth("POST /v1/assistant/messages", with(func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Text string `json:"text"`
			// Sandbox and ProjectID are what the app has open, if anything.
			Sandbox   string `json:"sandbox"`
			ProjectID int64  `json:"projectId"`
			// ID is the device's own for this message. With one, sending the
			// message again after losing the answer says it only once.
			ID string `json:"id"`
		}
		up := &upload{}
		if isForm(r) {
			var err error
			if up, err = readUpload(w, r); err != nil {
				return err
			}
			req.Text, req.Sandbox = up.text, up.sandbox
		} else if err := readJSON(r, &req); err != nil {
			return err
		}
		if len(req.ID) > 100 {
			return fail(http.StatusBadRequest, "The message's ID is too long")
		}
		files := assistant.Upload{Dir: up.dir}
		for _, f := range up.files {
			files.Names = append(files.Names, filepath.Base(f))
		}
		send := func() error { return s.Chat.Send(req.Text, s.viewing(req.Sandbox, req.ProjectID), files) }
		var err error
		if req.ID == "" {
			err = send()
		} else {
			// A new chat doesn't have it, so there it's no repeat.
			device, _ := r.Context().Value(deviceKey{}).(string)
			err = s.said.do(fmt.Sprintf("%s %d %s", device, s.Chat.Snapshot().State.Chat, req.ID), send)
		}
		if err != nil {
			up.remove()
		}
		return accept(w, err)
	}))
	auth("POST /v1/assistant/cancel", with(func(w http.ResponseWriter, r *http.Request) error {
		return accept(w, s.Chat.Cancel())
	}))
	auth("POST /v1/assistant/new", with(func(w http.ResponseWriter, r *http.Request) error {
		return accept(w, s.Chat.NewChat())
	}))
	auth("POST /v1/assistant/answer", with(func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Item   int64  `json:"item"`
			Option string `json:"option"`
		}
		if err := readJSON(r, &req); err != nil {
			return err
		}
		return accept(w, s.Chat.Answer(req.Item, req.Option))
	}))
	auth("POST /v1/assistant/settings", with(func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Model *string `json:"model"`
			Limit *int    `json:"limit"`
		}
		if err := readJSON(r, &req); err != nil {
			return err
		}
		return accept(w, s.Chat.Configure(req.Model, req.Limit))
	}))
}

// viewing names what the app has open. Names the server doesn't know are
// left out, so only its own words reach the assistant.
func (s *Server) viewing(sandbox string, project int64) assistant.Viewing {
	m := s.Monitor
	m.mu.Lock()
	defer m.mu.Unlock()
	var v assistant.Viewing
	if it, ok := m.lookup(sandbox); ok {
		return assistant.Viewing{Sandbox: it.rec.Name, Project: it.project.Name}
	}
	for _, p := range m.projects {
		if p.ID == project {
			v.Project = p.Name
		}
	}
	return v
}

// chatEvents streams the chat as /v1/events streams sandboxes. It is apart
// from that stream so only devices with the chat open get every word.
func (s *Server) chatEvents(w http.ResponseWriter, r *http.Request) error {
	device, _ := r.Context().Value(deviceKey{}).(string)
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch, cancel := s.Chat.Subscribe()
	defer cancel()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	recheck := time.NewTicker(recheckEvery)
	defer recheck.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-recheck.C:
			if !s.Devices.Has(device) {
				return nil
			}
			continue
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return nil
			}
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			b, _ := json.Marshal(ev)
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return nil
			}
		}
		if err := rc.Flush(); err != nil {
			return nil
		}
	}
}

// onceEach does each of the last maxOnce things it's given once. It forgets
// them when the server restarts. The zero value is ready to use.
type onceEach struct {
	mu   sync.Mutex
	done []string
}

const maxOnce = 200

// do calls f unless that has succeeded for key. A repeat waits for a call
// that's under way.
func (o *onceEach) do(key string, f func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if slices.Contains(o.done, key) {
		return nil
	}
	if err := f(); err != nil {
		return err
	}
	o.done = append(o.done, key)
	o.done = o.done[max(0, len(o.done)-maxOnce):]
	return nil
}
