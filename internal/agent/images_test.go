package agent

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestReplyImages(t *testing.T) {
	cases := []struct {
		name, text string
		want       []string
	}{
		{"markdown image", "Here it is:\n\n![login page](/tmp/shots/login.png)", []string{"/tmp/shots/login.png"}},
		{"backticks and trailing period", "Saved a screenshot to `/workspace/out/home.PNG`. Also /tmp/b.jpeg.", []string{"/workspace/out/home.PNG", "/tmp/b.jpeg"}},
		{"relative and home", "See docs/images/web.webp and ~/Desktop/a.gif", []string{"docs/images/web.webp", "~/Desktop/a.gif"}},
		{"quotes and lists", "- \"/tmp/a.jpg\"\n- '/tmp/b.png', (/tmp/c.png)", []string{"/tmp/a.jpg", "/tmp/b.png", "/tmp/c.png"}},
		{"file URL kept as a path", "file:///tmp/a.png", []string{"/tmp/a.png"}},
		{"web URLs left out", "https://example.com/a.png and http://localhost:3000/shot.jpg", nil},
		{"not an image", "/tmp/a.svg /tmp/a.png2 /tmp/a.pngs /tmp/a.png_x main.go", nil},
		{"duplicates once", "/tmp/a.png then ![again](/tmp/a.png)", []string{"/tmp/a.png"}},
		{"spaces in backticks", "Saved `/tmp/Login Screenshot.png`.", []string{"/tmp/Login Screenshot.png"}},
		{"spaces in angle brackets", "![login](</tmp/Login Screenshot.png>)", []string{"/tmp/Login Screenshot.png"}},
		{"spaces in a bare destination", "![login](/tmp/Login Screenshot.png)", []string{"/tmp/Login Screenshot.png"}},
		{"relative with spaces in backticks", "`shots/Home Page.webp`", []string{"shots/Home Page.webp"}},
		{"a destination's title", `![a](/tmp/a.png "The home page")`, []string{"/tmp/a.png"}},
		{"a command in backticks", "`cp a.png b.png`", []string{"a.png", "b.png"}},
		{"paths listed in backticks", "`/tmp/a.png /tmp/b.png`", []string{"/tmp/a.png", "/tmp/b.png"}},
		{"in the order written", "First `/tmp/z z.png`, then /tmp/a.png and ![b](</tmp/b b.png>)", []string{"/tmp/z z.png", "/tmp/a.png", "/tmp/b b.png"}},
		{"an image link inside backticks", "`![a](/tmp/a.png)`", []string{"/tmp/a.png"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ReplyImages(c.text); !slices.Equal(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}

	var many strings.Builder
	for i := range 30 {
		many.WriteString("/tmp/" + strings.Repeat("x", i+1) + ".png\n")
	}
	if n := len(ReplyImages(many.String())); n != maxReplyImages {
		t.Fatalf("a reply shows at most %d images, got %d", maxReplyImages, n)
	}
}

func TestImageType(t *testing.T) {
	for p, want := range map[string]string{"a.PNG": "image/png", "a.jpg": "image/jpeg", "a.webp": "image/webp", "a.svg": "", "a": ""} {
		if got := ImageType(p); got != want {
			t.Errorf("%s: got %q, want %q", p, got, want)
		}
	}
}

// gnuTools skips a test on systems without the GNU stat and base64 that
// sandboxes have, such as macOS.
func gnuTools(t *testing.T) {
	t.Helper()
	if exec.Command("bash", "-c", "stat -c %s / && echo | base64 -w0").Run() != nil {
		t.Skip("needs GNU stat and base64")
	}
}

func runImageScript(t *testing.T, dir, p, tag string) (Image, error) {
	t.Helper()
	cmd := exec.Command("bash", "-c", ImageScript(p, tag))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("script failed: %v", err)
	}
	return ParseImage(string(out))
}

func TestImageScript(t *testing.T) {
	gnuTools(t)
	dir := t.TempDir()
	data := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0, 1, 2, 255}, 5000)...)
	if err := os.MkdirAll(filepath.Join(dir, "shots"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shots", "a b's.png"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{filepath.Join(dir, "shots", "a b's.png"), "shots/a b's.png", "~/shots/a b's.png"} {
		img, err := runImageScript(t, dir, p, "")
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if !bytes.Equal(img.Data, data) || img.Same || !ValidTag(img.Tag) {
			t.Fatalf("%s: read %d bytes, tag %q, same %v", p, len(img.Data), img.Tag, img.Same)
		}
		again, err := runImageScript(t, dir, p, img.Tag)
		if err != nil || !again.Same || again.Data != nil || again.Tag != img.Tag {
			t.Fatalf("%s: with its tag: %+v %v", p, again, err)
		}
	}

	if _, err := runImageScript(t, dir, "shots/gone.png", ""); !errors.Is(err, ErrNoImage) {
		t.Fatalf("a missing file: %v", err)
	}
	if _, err := runImageScript(t, dir, "shots", ""); !errors.Is(err, ErrNoImage) {
		t.Fatalf("a directory: %v", err)
	}
	// A tag that isn't one is never put in the script.
	if s := ImageScript("a.png", "1-2' ; rm -rf / ; '"); strings.Contains(s, "rm -rf") {
		t.Fatal("an invalid tag reached the script")
	}
}

func TestParseImage(t *testing.T) {
	if _, err := ParseImage("12-34\nlarge\n"); !errors.Is(err, ErrLargeImage) {
		t.Fatalf("large: %v", err)
	}
	if _, err := ParseImage("bash: oops\n"); err == nil {
		t.Fatal("garbage should fail")
	}
	if _, err := ParseImage("12-34\ndata\n!!!"); err == nil {
		t.Fatal("bad base64 should fail")
	}
}
