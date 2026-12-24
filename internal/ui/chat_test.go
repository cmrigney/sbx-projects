package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/cmrigney/sbx-projects/internal/assistant"
)

// fakeChat records what the view asks of the assistant.
type fakeChat struct {
	ev     assistant.Event
	sent   []string
	images map[int64][]byte
	view   assistant.Viewing
}

func (f *fakeChat) Snapshot() assistant.Event { return f.ev }
func (f *fakeChat) Subscribe() (<-chan assistant.Event, func()) {
	ch := make(chan assistant.Event, 1)
	ch <- f.ev
	return ch, func() {}
}
func (f *fakeChat) Send(text string, v assistant.Viewing, _ assistant.Upload) error {
	f.sent, f.view = append(f.sent, "send "+text), v
	return nil
}
func (f *fakeChat) Cancel() error  { f.sent = append(f.sent, "cancel"); return nil }
func (f *fakeChat) NewChat() error { f.sent = append(f.sent, "new"); return nil }
func (f *fakeChat) Answer(_ int64, o string) error {
	f.sent = append(f.sent, "answer "+o)
	return nil
}
func (f *fakeChat) Configure(m *string, _ *int) error {
	f.sent = append(f.sent, "model "+*m)
	return nil
}

func (f *fakeChat) Image(id int64) (string, []byte, error) {
	if b, ok := f.images[id]; ok {
		return "image/png", b, nil
	}
	return "", nil, assistant.ErrNoImage
}

func (f *fakeChat) last() string {
	if len(f.sent) == 0 {
		return ""
	}
	return f.sent[len(f.sent)-1]
}

func press(c *chatView, keys ...string) {
	for _, k := range keys {
		c.key(keyPress(k))
	}
}

func keyPress(k string) tea.KeyPressMsg {
	switch k {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return tea.KeyPressMsg{Code: []rune(k)[0], Text: k}
}

func chatText(c *chatView, w, h int) string {
	b := newBuf(w, h)
	c.draw(b, 0, 0, w, h, 0)
	var out strings.Builder
	for _, row := range b.c {
		for _, cell := range row {
			out.WriteRune(cell.r)
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func TestChatDrawsEveryKind(t *testing.T) {
	c := newChatView(&fakeChat{ev: assistant.Event{Type: "snapshot", State: assistant.State{Status: "working"}, Items: []assistant.Item{
		{ID: 1, Kind: "user", Text: "What's up?", Files: []assistant.File{{Name: "a.png"}, {Name: "b.pdf"}}}, {ID: 2, Kind: "tool", Title: "Looked around", Status: "done", Sandbox: "claude-a"},
		{ID: 3, Kind: "tool", Title: "Broke", Status: "failed", Text: "it\x1b[31m broke"}, {ID: 4, Kind: "text", Text: "**Fine**"},
		{ID: 5, Kind: "notice", Text: "Stopped"}, {ID: 6, Kind: "error", Text: "Oh no"}}}})
	got := chatText(c, 40, 20)
	for _, want := range []string{"› What's up?", "Attached: a.png, b.pdf", "✓ Looked around  claude-a", "✗ Broke", "it[31m broke", "Fine", "Stopped", "Oh no", "Working…", "Message the assistant"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.ContainsRune(got, '\x1b') {
		t.Error("an escape reached the screen")
	}
}

func TestChatDrawsPictures(t *testing.T) {
	// Red above blue, wider than the chat.
	img := image.NewRGBA(image.Rect(0, 0, 400, 200))
	draw.Draw(img, image.Rect(0, 0, 400, 100), image.NewUniform(color.RGBA{255, 0, 0, 255}), image.Point{}, draw.Src)
	draw.Draw(img, image.Rect(0, 100, 400, 200), image.NewUniform(color.RGBA{0, 0, 255, 255}), image.Point{}, draw.Src)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	f := &fakeChat{images: map[int64][]byte{7: b.Bytes()}, ev: assistant.Event{Type: "snapshot", Items: []assistant.Item{
		{ID: 1, Kind: "image", Text: "Lost", Image: &assistant.Image{ID: 6, Width: 9, Height: 9}},
		{ID: 2, Kind: "image", Text: "Flag", Image: &assistant.Image{ID: 7, Width: 400, Height: 200}}}}}
	c := newChatView(f)
	if got := chatText(c, 40, 30); !strings.Contains(got, "Picture: Flag") {
		t.Fatalf("before it's read:\n%s", got)
	}
	n := 0
	for cmd := c.loadPicture(); cmd != nil; n++ {
		cmd = c.gotPicture(cmd().(pictureMsg))
	}
	got := chatText(c, 40, 30)
	if n != 2 || !strings.Contains(got, "Lost (this picture isn't kept") || strings.Count(got, strings.Repeat("▀", 40)) != 10 {
		t.Fatalf("read %d:\n%s", n, got)
	}
	lines := c.thumbs[7].lines(40, 24)
	first, last := lines[0].segs[0], lines[len(lines)-1].segs[39]
	if first.f != "#ff0000" || last.f != "#0000ff" || last.bg != "#0000ff" {
		t.Fatalf("colours = %+v, %+v", first, last)
	}
	// Opening is only where there's a viewer, and takes the newest.
	if c.showPicture() != nil {
		t.Fatal("opened a picture with nowhere to")
	}
	var opened int64
	c.show = func(id int64) tea.Cmd { opened = id; return nil }
	if c.showPicture(); opened != 7 {
		t.Fatalf("opened %d", opened)
	}
}

func TestShrinkTakesAnyShape(t *testing.T) {
	for _, r := range []image.Rectangle{image.Rect(0, 0, 1, 1), image.Rect(5, 5, 8, 4000), image.Rect(0, 0, 4000, 1)} {
		th := shrink(image.NewRGBA(r), thumbW, thumbH)
		if l := th.lines(30, 10); len(l) < 1 || len(l) > 10 || segsWidth(l[0].segs) > 30 {
			t.Errorf("%v: %d lines", r, len(l))
		}
		if th.px[0] != [3]uint8{255, 255, 255} {
			t.Errorf("see-through is %v, want white", th.px[0])
		}
	}
}

func TestChatAnswersAQuestion(t *testing.T) {
	f := &fakeChat{ev: assistant.Event{Type: "snapshot", State: assistant.State{Status: "waiting"}, Items: []assistant.Item{
		{ID: 1, Kind: "ask", Text: "Open it?", Options: []assistant.Option{{ID: "yes", Label: "Open draft PR"}, {ID: "no", Label: "Don't"}}}}}}
	c := newChatView(f)
	press(c, "enter")
	if len(f.sent) != 0 {
		t.Fatalf("Enter alone agreed: %v", f.sent)
	}
	press(c, "2")
	if f.last() != "answer no" {
		t.Fatalf("sent = %v", f.sent)
	}
	press(c, "tab", "enter")
	if f.last() != "answer yes" {
		t.Fatalf("sent = %v", f.sent)
	}
	// As dictation types it.
	c.pick = -1
	c.paste("No. ")
	press(c, "enter")
	if f.last() != "answer no" {
		t.Fatalf("sent = %v", f.sent)
	}
	press(c, "h", "i", "enter")
	if f.last() != "send hi" {
		t.Fatalf("sent = %v", f.sent)
	}
}

// The question before an agent works in the user's folder has a long path in
// it, and all of it has to show on a Wio Terminal's narrow screen.
func TestChatShowsALongPathInAQuestion(t *testing.T) {
	dir := "/Users/someone/Development/clients/a-rather-long-project-name"
	c := newChatView(&fakeChat{ev: assistant.Event{Type: "snapshot", State: assistant.State{Status: "waiting"}, Items: []assistant.Item{
		{ID: 1, Kind: "ask", Text: "Start an agent directly in your project folder " + dir + ", on branch main?",
			Options: []assistant.Option{{ID: "yes", Label: "Start there"}, {ID: "no", Label: "Don't"}}}}}})
	got := chatText(c, 32, 16)
	if flat := strings.Join(strings.Fields(got), ""); !strings.Contains(flat, dir+",onbranchmain?") || !strings.Contains(got, "Start there") {
		t.Fatalf("cut short:\n%s", got)
	}
}

func TestChatScrollsAndFollows(t *testing.T) {
	c := newChatView(&fakeChat{ev: assistant.Event{Type: "snapshot", State: assistant.State{Status: "idle"},
		Items: []assistant.Item{{ID: 1, Kind: "text", Text: strings.Repeat("line\n\n", 30) + "the end"}}}})
	if got := chatText(c, 30, 10); !strings.Contains(got, "the end") {
		t.Fatalf("doesn't start at the end:\n%s", got)
	}
	c.scroll(-5)
	c.take(assistant.Event{Type: "change", State: c.state, Items: []assistant.Item{{ID: 2, Kind: "text", Text: "newer"}}})
	if got := chatText(c, 30, 10); strings.Contains(got, "newer") || !strings.Contains(got, "more") {
		t.Fatalf("new words moved the view:\n%s", got)
	}
	c.scroll(100)
	if got := chatText(c, 30, 10); !strings.Contains(got, "newer") || !c.follow {
		t.Fatalf("scrolling down doesn't follow again:\n%s", got)
	}
}

func TestChatInputWraps(t *testing.T) {
	c := newChatView(&fakeChat{})
	c.paste("one two three\nfour")
	lines := c.inputLines(10)
	if len(lines) != 3 {
		t.Fatalf("%d lines", len(lines))
	}
	c.paste(strings.Repeat("x", 200))
	if n := len(c.inputLines(10)); n != 5 {
		t.Fatalf("%d lines, want no more than 5", n)
	}
}

func TestChatInTheTUI(t *testing.T) {
	m, _ := newTestModel(t)
	f := &fakeChat{ev: assistant.Event{Type: "snapshot", State: assistant.State{Status: "idle", Title: "Morning"},
		Items: []assistant.Item{{ID: 1, Kind: "tool", Title: "Started a sandbox", Status: "done", Sandbox: "claude-a"}}}}
	m.chat = newChatView(f)
	m.chat.viewing, m.chat.open = m.viewing, m.openFromChat
	drain(m, m.listCmd())
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m.sel = "claude-b"
	m.Update(keyPress("a"))
	if !m.chatOpen || !strings.Contains(m.View().Content, "Assistant · Morning") {
		t.Fatal("a doesn't open the chat")
	}
	// Letters that are shortcuts elsewhere are typed here.
	for _, k := range []string{"x", "q", "enter"} {
		m.Update(keyPress(k))
	}
	if f.last() != "send xq" || f.view.Sandbox != "claude-b" || f.view.Project != "repo" {
		t.Fatalf("sent = %v, viewing = %+v", f.sent, f.view)
	}
	m.openFromChat("claude-a")
	if m.chatOpen || m.sel != "claude-a" {
		t.Fatalf("open = %v, sel = %s", m.chatOpen, m.sel)
	}
	m.Update(keyPress("a"))
	m.Update(keyPress("esc"))
	if m.chatOpen {
		t.Fatal("esc doesn't close the chat")
	}
}
