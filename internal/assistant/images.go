package assistant

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cmrigney/sbx-projects/internal/agent"
)

// ShowImages is the tool that calls Host.Show. The chat has the pictures, so
// it doesn't list the tool as a step.
const ShowImages = "show_images"

const (
	// MaxImages is how many pictures one call shows.
	MaxImages = 12
	// maxPixels keeps a picture to what a phone can draw.
	maxPixels = 40_000_000
	// keepImages is how many bytes of pictures a chat keeps.
	keepImages = 200 << 20
)

// ErrNoImage is a picture the chat doesn't keep, or never had.
var ErrNoImage = errors.New("The chat doesn't keep this picture anymore")

// Image reads a picture of the chat from the store, which every process
// shares.
func (s *Service) Image(id int64) (string, []byte, error) {
	ctype, data, err := s.o.Store.AssistantImage(id)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoImage
	}
	return ctype, data, err
}

// readImage checks that the chat can show data, and returns its type and
// size.
func readImage(name string, data []byte) (string, *Image, error) {
	c, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", nil, fmt.Errorf("%s isn't a PNG, JPEG or GIF image", name)
	}
	if c.Width < 1 || c.Height < 1 || c.Width > maxPixels/c.Height {
		return "", nil, fmt.Errorf("%s is %d×%d, which is too large to show. Make it smaller first", name, c.Width, c.Height)
	}
	return "image/" + format, &Image{Width: c.Width, Height: c.Height}, nil
}

// keepFiles lists what came with a message, keeping a copy of the images
// for the chat to show. One that can't be shown is listed by name.
func (s *Service) keepFiles(up Upload) []File {
	var out []File
	for _, p := range up.paths() {
		f := File{Name: filepath.Base(p)}
		if st, err := os.Stat(p); err == nil && agent.ImageType(p) != "" && st.Size() <= agent.MaxImage {
			if data, err := os.ReadFile(p); err == nil {
				if ctype, im, err := readImage(f.Name, data); err == nil {
					if im.ID, err = s.o.Store.AddAssistantImage(ctype, data, keepImages); err == nil {
						f.Image = im
					} else {
						slog.Warn("assistant: keep an attached image", "err", err)
					}
				}
			}
		}
		out = append(out, f)
	}
	return out
}

func (h *host) Show(ctx context.Context, pics []Picture) error {
	types, items := make([]string, len(pics)), make([]Item, len(pics))
	for i, p := range pics {
		ctype, im, err := readImage(p.Name, p.Data)
		if err != nil {
			return err
		}
		types[i] = ctype
		items[i] = Item{Kind: KindImage, Text: cmp.Or(strings.TrimSpace(p.Caption), path.Base(p.Name)), Image: im}
	}
	s := h.s
	s.mu.Lock()
	defer s.mu.Unlock()
	// A picture that comes late would land in a new chat.
	if s.turn == nil || s.turn.stopped || ctx.Err() != nil {
		return errors.New("The user stopped this")
	}
	for i, p := range pics {
		id, err := s.o.Store.AddAssistantImage(types[i], p.Data, keepImages)
		if err != nil {
			return fmt.Errorf("Could not keep the picture: %w", err)
		}
		items[i].Image.ID = id
	}
	for _, it := range items {
		s.add(it)
	}
	return nil
}
