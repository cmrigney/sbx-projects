package ui

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/cmrigney/sbx-projects/internal/assistant"
)

// thumbW and thumbH are the largest a preview is kept, in pixels. A cell
// shows two, one above the other.
const (
	thumbW = 160
	thumbH = 80
)

// thumb is a picture made small enough to draw with half blocks.
type thumb struct {
	w, h int
	px   [][3]uint8
	// gone says the chat doesn't keep the picture, or it can't be read.
	gone bool
}

type pictureMsg struct {
	id int64
	t  *thumb
}

// loadPicture reads the newest picture that has no preview yet, one at a
// time so a long chat doesn't decode them all at once.
func (c *chatView) loadPicture() tea.Cmd {
	if c.loading {
		return nil
	}
	for i := len(c.items) - 1; i >= 0; i-- {
		im := c.items[i].Image
		if im == nil || c.thumbs[im.ID] != nil {
			continue
		}
		c.loading = true
		src, id := c.src, im.ID
		return func() tea.Msg {
			t := &thumb{gone: true}
			if _, data, err := src.Image(id); err == nil {
				if img, _, err := image.Decode(bytes.NewReader(data)); err == nil {
					t = shrink(img, thumbW, thumbH)
				}
			}
			return pictureMsg{id, t}
		}
	}
	return nil
}

func (c *chatView) gotPicture(msg pictureMsg) tea.Cmd {
	c.loading = false
	c.thumbs[msg.id] = msg.t
	return c.loadPicture()
}

// fit is the size of w×h scaled down into maxW×maxH.
func fit(w, h, maxW, maxH int) (int, int) {
	if w > maxW {
		w, h = maxW, h*maxW/w
	}
	if h > maxH {
		w, h = w*maxH/h, maxH
	}
	return max(1, w), max(1, h)
}

// shrink averages up to 4×4 points for each pixel, so a large picture takes
// no longer than a small one. What is see-through shows on white.
func shrink(img image.Image, maxW, maxH int) *thumb {
	b := img.Bounds()
	w, h := fit(b.Dx(), b.Dy(), maxW, maxH)
	t := &thumb{w: w, h: h, px: make([][3]uint8, w*h)}
	for y := range h {
		for x := range w {
			var sum [3]uint32
			for i := range 16 {
				sx := b.Min.X + (x*8+i%4*2+1)*b.Dx()/(w*8)
				sy := b.Min.Y + (y*8+i/4*2+1)*b.Dy()/(h*8)
				r, g, bl, a := img.At(sx, sy).RGBA()
				for j, v := range [3]uint32{r, g, bl} {
					sum[j] += (v + 0xffff - a) >> 8
				}
			}
			t.px[y*w+x] = [3]uint8{uint8(sum[0] / 16), uint8(sum[1] / 16), uint8(sum[2] / 16)}
		}
	}
	return t
}

// lines draws the picture in at most w×h cells.
func (t *thumb) lines(w, h int) []Line {
	tw, th := fit(t.w, t.h, w, h*2)
	at := func(x, y int) string {
		if y >= th {
			return ""
		}
		p := t.px[(y*t.h/th)*t.w+x*t.w/tw]
		return fmt.Sprintf("#%02x%02x%02x", p[0], p[1], p[2])
	}
	var out []Line
	for y := 0; y < th; y += 2 {
		var l Line
		for x := range tw {
			l.segs = append(l.segs, S("▀", at(x, y)).onBg(at(x, y+1)))
		}
		out = append(out, l)
	}
	return out
}

// pictureLines are a picture of the chat with its caption.
func (c *chatView) pictureLines(it assistant.Item, w int) []Line {
	var out []Line
	text := printable(it.Text)
	switch t := c.thumbs[it.Image.ID]; {
	case t == nil:
		text = "Picture: " + text
	case t.gone:
		text += " (this picture isn't kept anymore)"
	default:
		// All of it fits on the screen with its caption.
		out = t.lines(min(w, thumbW), max(4, min(24, c.room-3)))
	}
	for _, p := range strings.Split(text, "\n") {
		for _, s := range wrap(p, w) {
			out = append(out, L(S(s, cDim)))
		}
	}
	if c.show != nil {
		id := it.Image.ID
		for i := range out {
			out[i] = out[i].click(func() tea.Cmd { return c.show(id) })
		}
	}
	return out
}

// showPicture opens the newest picture full size.
func (c *chatView) showPicture() tea.Cmd {
	for i := len(c.items) - 1; i >= 0 && c.show != nil; i-- {
		if im := c.items[i].Image; im != nil {
			return c.show(im.ID)
		}
	}
	return nil
}

func (c *chatView) hasPicture() bool {
	for _, it := range c.items {
		if it.Image != nil {
			return true
		}
	}
	return false
}

// openPicture shows a picture in the system's viewer, from a copy.
func (m *Model) openPicture(id int64) tea.Cmd {
	ctype, data, err := m.chat.src.Image(id)
	if err != nil {
		m.chat.note(err)
		return nil
	}
	if m.mock {
		return m.say("Would open the picture in your image viewer", cOk)
	}
	return func() tea.Msg {
		dir, err := os.MkdirTemp("", "sbx-projects-")
		if err != nil {
			return pictureOpenedMsg{err}
		}
		p := filepath.Join(dir, fmt.Sprintf("picture-%d.%s", id, strings.TrimPrefix(ctype, "image/")))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return pictureOpenedMsg{err}
		}
		bin := "xdg-open"
		if runtime.GOOS == "darwin" {
			bin = "open"
		}
		return pictureOpenedMsg{exec.Command(bin, p).Run()}
	}
}

type pictureOpenedMsg struct{ err error }
