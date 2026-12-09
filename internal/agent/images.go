package agent

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// MaxImage is the largest image read out of a sandbox, in bytes.
const MaxImage = 20 << 20

// maxReplyImages caps how many images one reply shows.
const maxReplyImages = 12

// ImageTypes are the image types shown from a reply, by extension. SVG is
// left out on purpose: opened on its own it can run script on the API's
// origin, where the web app keeps its token.
var ImageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

// imageToken finds paths without spaces that end in an image extension.
// A token stops at whitespace, quotes, backticks and markdown's brackets,
// so it finds the path in “/tmp/a.png” or (/tmp/a.png) alike.
var imageToken = regexp.MustCompile("(?i)[^\\s`\"'()<>\\[\\]{}*|,;]+\\.(?:png|jpe?g|gif|webp)")

// codeSpan is text in backticks, which can be a whole path with spaces.
var codeSpan = regexp.MustCompile("`([^`\n]+)`")

// imageDest is what looks like a markdown image's or link's destination in
// text that markdown didn't take as one: most often a path with spaces
// written without angle brackets, which clients show in the gallery.
var imageDest = regexp.MustCompile(`\]\(\s*(?:<([^<>\n]+)>|([^()\n]+?))(?:\s+(?:"[^"\n]*"|'[^'\n]*'))?\s*\)`)

// replyMarkdown parses a reply the way clients render it: CommonMark with
// GitHub's extensions.
var replyMarkdown = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote))

// ReplyImages lists the image files a reply names, in the order they first
// appear. They may be absolute, relative to the workspace or start with ~/.
// The reply is read as markdown, so every image a client draws is listed
// whole, reference images and paths with spaces or parentheses included.
// Elsewhere a path with spaces is found in backticks; in plain text only
// the part after its last space could be told from the words around it.
// URLs are left out; clients already show those as links.
func ReplyImages(reply string) []string {
	src := []byte(reply)
	var out []string
	seen := map[string]bool{}
	add := func(ps ...string) {
		for _, p := range ps {
			if !seen[p] && len(out) < maxReplyImages {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	// Runs of plain text are scanned together, as markdown splits them at
	// characters such as _ that are often in a path.
	var run []byte
	flush := func() {
		add(textImages(string(run))...)
		run = run[:0]
	}
	lines := func(n ast.Node) {
		flush()
		var b []byte
		for i := 0; i < n.Lines().Len(); i++ {
			seg := n.Lines().At(i)
			b = append(b, seg.Value(src)...)
		}
		add(textImages(string(b))...)
	}
	_ = ast.Walk(replyMarkdown.Parser().Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch n := n.(type) {
		case *ast.Text:
			if entering {
				run = append(run, n.Value(src)...)
				if n.SoftLineBreak() || n.HardLineBreak() {
					run = append(run, '\n')
				}
			}
			return ast.WalkContinue, nil
		case *ast.String:
			if entering {
				run = append(run, n.Value...)
			}
			return ast.WalkContinue, nil
		}
		flush()
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Image:
			add(destImage(n.Destination)...)
		case *ast.Link:
			add(destImage(n.Destination)...)
		case *ast.AutoLink:
			return ast.WalkSkipChildren, nil
		case *ast.CodeSpan:
			var b []byte
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					b = append(b, t.Value(src)...)
				}
			}
			add(textImages("`" + string(b) + "`")...)
			return ast.WalkSkipChildren, nil
		case *ast.CodeBlock, *ast.FencedCodeBlock, *ast.HTMLBlock:
			lines(n)
			return ast.WalkSkipChildren, nil
		case *ast.RawHTML:
			var b []byte
			for i := 0; i < n.Segments.Len(); i++ {
				seg := n.Segments.At(i)
				b = append(b, seg.Value(src)...)
			}
			add(textImages(string(b))...)
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	flush()
	return out
}

// destImage is a markdown destination as a path to an image, if it is one,
// with its escapes and entities resolved as a client resolves them.
func destImage(dest []byte) []string {
	d := util.UnescapePunctuations(util.ResolveEntityNames(util.ResolveNumericReferences(dest)))
	if p, ok := imageFile(string(d)); ok {
		return []string{p}
	}
	return nil
}

// textImages lists the image files text names, in the order they appear,
// for text that markdown left as text or code.
func textImages(text string) []string {
	type found struct {
		at int
		p  string
	}
	var all []found
	// Paths taken whole are blanked out, so the token scan doesn't find
	// their last part again.
	masked := []byte(text)
	take := func(src string, m []int, g0, g1 int) {
		if p, ok := imageFile(strings.TrimSpace(src[g0:g1])); ok {
			all = append(all, found{g0, p})
			for i := m[0]; i < m[1]; i++ {
				masked[i] = ' '
			}
		}
	}
	for _, m := range codeSpan.FindAllStringSubmatchIndex(text, -1) {
		c := strings.TrimSpace(text[m[2]:m[3]])
		// A command or a list of paths is left to the token scan.
		if f := strings.Fields(c); len(f) > 1 && (!strings.Contains(f[0], "/") || allImages(f)) {
			continue
		}
		take(text, m, m[2], m[3])
	}
	rest := string(masked)
	for _, m := range imageDest.FindAllStringSubmatchIndex(rest, -1) {
		if m[2] >= 0 {
			take(rest, m, m[2], m[3])
		} else {
			take(rest, m, m[4], m[5])
		}
	}
	rest = string(masked)
	for _, m := range imageToken.FindAllStringIndex(rest, -1) {
		// The extension must end the word: not "a.png2" or "a.pngs".
		if m[1] < len(rest) {
			if c := rest[m[1]]; c == '_' || c == '-' || c == '/' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
				continue
			}
		}
		if p, ok := imageFile(rest[m[0]:m[1]]); ok {
			all = append(all, found{m[0], p})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at < all[j].at })
	out := make([]string, len(all))
	for i, f := range all {
		out[i] = f.p
	}
	return out
}

// imageFile is p as a path to an image in the sandbox, if it is one.
func imageFile(p string) (string, bool) {
	p = strings.TrimPrefix(p, "file://")
	if p == "" || strings.Contains(p, "://") || strings.HasPrefix(strings.ToLower(p), "data:") || strings.ContainsAny(p, "\x00\n") {
		return "", false
	}
	return p, ImageType(p) != ""
}

func allImages(fields []string) bool {
	for _, f := range fields {
		if ImageType(f) == "" {
			return false
		}
	}
	return true
}

// ImageType is the content type an image is served as, or "" for a file
// that isn't one of ImageTypes.
func ImageType(p string) string {
	return ImageTypes[strings.ToLower(path.Ext(p))]
}

// Image is what ImageScript read.
type Image struct {
	// Tag is the SHA-256 of the bytes read, so it changes whenever they do.
	Tag string
	// Same says the file still has the tag the caller had, so Data is empty.
	Same bool
	Data []byte
}

var (
	ErrNoImage    = errors.New("the image isn't there anymore")
	ErrLargeImage = fmt.Errorf("the image is larger than %d MB", MaxImage>>20)
	imageTag      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidTag says whether tag could have come from ImageScript, so only
// those are put in a script.
func ValidTag(tag string) bool { return imageTag.MatchString(tag) }

// ImageScript reads an image in the sandbox. Relative paths are taken from
// the workspace, where scripts run. The file is read once, and no more than
// one byte past MaxImage of it, into a copy that is both tagged and sent:
// the file can change while it is read, but the tag always matches the
// bytes. With a tag the copy still has, only the tag is sent back. The
// bytes are sent as base64 so stdout stays text.
func ImageScript(p, tag string) string {
	if !ValidTag(tag) {
		tag = ""
	}
	return fmt.Sprintf(`# @@image
p=$(printf '%%s' '%s' | base64 -d)
case "$p" in "~/"*) p="$HOME/${p#\~/}" ;; esac
if [ ! -f "$p" ] || [ ! -r "$p" ]; then echo missing; exit 0; fi
t=$(mktemp) || exit 1
trap 'rm -f -- "$t"' EXIT
head -c %d -- "$p" > "$t" || exit 1
if [ "$(stat -c %%s -- "$t")" -gt %d ]; then echo large; exit 0; fi
tag=$(sha256sum -- "$t" | cut -d' ' -f1)
echo "$tag"
if [ "$tag" = '%s' ]; then echo same; exit 0; fi
echo data
base64 -w0 -- "$t"
`, base64.StdEncoding.EncodeToString([]byte(p)), MaxImage+1, MaxImage, tag)
}

// ParseImage reads ImageScript's output.
func ParseImage(out string) (Image, error) {
	lines := strings.SplitN(out, "\n", 3)
	switch strings.TrimSpace(lines[0]) {
	case "missing":
		return Image{}, ErrNoImage
	case "large":
		return Image{}, ErrLargeImage
	}
	if len(lines) < 2 || !ValidTag(strings.TrimSpace(lines[0])) {
		return Image{}, fmt.Errorf("unexpected answer reading the image: %q", imageAnswer(out))
	}
	img := Image{Tag: strings.TrimSpace(lines[0])}
	switch strings.TrimSpace(lines[1]) {
	case "same":
		img.Same = true
		return img, nil
	case "data":
		if len(lines) < 3 {
			return Image{}, errors.New("the image came back empty")
		}
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[2]))
		if err != nil {
			return Image{}, fmt.Errorf("the image came back garbled: %w", err)
		}
		if len(b) > MaxImage {
			return Image{}, ErrLargeImage
		}
		img.Data = b
		return img, nil
	}
	return Image{}, fmt.Errorf("unexpected answer reading the image: %q", imageAnswer(out))
}

func imageAnswer(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
