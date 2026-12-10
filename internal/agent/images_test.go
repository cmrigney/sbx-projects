package agent

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
		{"parentheses in a destination", "![Login](/tmp/login(1).png)", []string{"/tmp/login(1).png"}},
		{"a reference image with spaces", "![Login][shot]\n\n[shot]: </tmp/Login Screenshot.png>", []string{"/tmp/Login Screenshot.png"}},
		{"reference images", "![a][s] and ![t]\n\n[s]: /tmp/s.png \"Title\"\n[t]: shots/t.png", []string{"/tmp/s.png", "shots/t.png"}},
		{"escapes and entities in a destination", `![a](/tmp/a\_b.png) ![c](/tmp/c&amp;d.png)`, []string{"/tmp/a_b.png", "/tmp/c&d.png"}},
		{"underscores in plain text", "Saved /tmp/my_shot_1.png and shots/a_b_c.png.", []string{"/tmp/my_shot_1.png", "shots/a_b_c.png"}},
		{"in emphasis, links and tables", "**/tmp/a.png** [see](/tmp/l.png)\n\n| shot |\n| --- |\n| /tmp/t.png |", []string{"/tmp/a.png", "/tmp/l.png", "/tmp/t.png"}},
		{"in code blocks and HTML", "```\nopen /tmp/f.png\n```\n\n    /tmp/i.png\n\n<img src=\"/tmp/h.png\"> <b>/tmp/r.png</b>", []string{"/tmp/f.png", "/tmp/i.png", "/tmp/h.png", "/tmp/r.png"}},
		{"the web app's test reply", "![accent](/tmp/café.png)\n\n    ![code](/tmp/indented.png)\n\n![angle](</tmp/a b.png>)\n\n![raw](/tmp/Login Screenshot.png)\n\n![ref][r]\n\n![parens](/tmp/login(1).png)\n\n![spaced ref][s]\n\n![escaped](/tmp/a\\_b.png) ![entity](/tmp/c&amp;d.png)\n\n[r]: /tmp/ref.png\n[s]: </tmp/Ref Shot.png>", []string{"/tmp/café.png", "/tmp/indented.png", "/tmp/a b.png", "/tmp/Login Screenshot.png", "/tmp/ref.png", "/tmp/login(1).png", "/tmp/Ref Shot.png", "/tmp/a_b.png", "/tmp/c&d.png"}},
		{"autolinks left out", "<https://example.com/a.png> www.example.com/b.png", nil},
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

// gnuTools skips a test on systems without the GNU tools that sandboxes
// have, such as macOS.
func gnuTools(t *testing.T) {
	t.Helper()
	if exec.Command("bash", "-c", "stat -c %s / && echo | base64 -w0 && echo | sha256sum && echo | head -c 1 -- -").Run() != nil {
		t.Skip("needs GNU stat, base64, sha256sum and head")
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

	// A screenshot taken again at the same size, within the same second,
	// is still a change.
	shot := filepath.Join(dir, "shots", "same.png")
	stamp := time.Unix(1700000000, 0)
	write := func(b string) {
		t.Helper()
		if err := os.WriteFile(shot, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(shot, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write("AAAA")
	first, err := runImageScript(t, dir, shot, "")
	if err != nil {
		t.Fatal(err)
	}
	write("BBBB")
	second, err := runImageScript(t, dir, shot, first.Tag)
	if err != nil || second.Same || string(second.Data) != "BBBB" {
		t.Fatalf("rewritten at the same size and time: %+v %v", second, err)
	}

	// A file over the limit is refused, and none of it is sent.
	big := filepath.Join(dir, "shots", "big.png")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, 3*MaxImage); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", ImageScript(big, ""))
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "large\n" {
		t.Fatalf("a large file: %q", out)
	}
	if _, err := ParseImage(string(out)); !errors.Is(err, ErrLargeImage) {
		t.Fatalf("a large file: %v", err)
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
	tag := strings.Repeat("ab", 32)
	if _, err := ParseImage("large\n"); !errors.Is(err, ErrLargeImage) {
		t.Fatalf("large: %v", err)
	}
	// Even if the script were to send more than the limit, it's refused.
	over := base64.StdEncoding.EncodeToString(make([]byte, MaxImage+1))
	if _, err := ParseImage(tag + "\ndata\n" + over); !errors.Is(err, ErrLargeImage) {
		t.Fatalf("over the limit: %v", err)
	}
	if img, err := ParseImage(tag + "\nsame\n"); err != nil || !img.Same || img.Tag != tag {
		t.Fatalf("same: %+v %v", img, err)
	}
	if _, err := ParseImage("12-34\nsame\n"); err == nil {
		t.Fatal("an old-style tag should fail")
	}
	if _, err := ParseImage("bash: oops\n"); err == nil {
		t.Fatal("garbage should fail")
	}
	if _, err := ParseImage(tag + "\ndata\n!!!"); err == nil {
		t.Fatal("bad base64 should fail")
	}
}
