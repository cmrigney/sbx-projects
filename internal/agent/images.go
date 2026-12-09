package agent

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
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

// imageDest is a markdown image's or link's destination: <a b.png>, or
// everything up to the closing parenthesis but an optional "title". A
// path with spaces is often written without the angle brackets.
var imageDest = regexp.MustCompile(`\]\(\s*(?:<([^<>\n]+)>|([^()\n]+?))(?:\s+(?:"[^"\n]*"|'[^'\n]*'))?\s*\)`)

// ReplyImages lists the image files a reply names, in the order they first
// appear. They may be absolute, relative to the workspace or start with ~/.
// A path with spaces is found in backticks or as a markdown destination;
// elsewhere only the part after its last space could be told from the
// words around it. URLs are left out; clients already show those as links.
func ReplyImages(text string) []string {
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

	var out []string
	seen := map[string]bool{}
	for _, f := range all {
		if seen[f.p] {
			continue
		}
		seen[f.p] = true
		out = append(out, f.p)
		if len(out) == maxReplyImages {
			break
		}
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
	// Tag changes whenever the file does: its size and modification time.
	Tag string
	// Same says the file still has the tag the caller had, so Data is empty.
	Same bool
	Data []byte
}

var (
	ErrNoImage    = errors.New("the image isn't there anymore")
	ErrLargeImage = fmt.Errorf("the image is larger than %d MB", MaxImage>>20)
	imageTag      = regexp.MustCompile(`^[0-9]+-[0-9]+$`)
)

// ValidTag says whether tag could have come from ImageScript, so only
// those are put in a script.
func ValidTag(tag string) bool { return imageTag.MatchString(tag) }

// ImageScript reads an image in the sandbox. Relative paths are taken from
// the workspace, where scripts run. With a tag the file still has, only the
// tag is sent back. The file is sent as base64 so stdout stays text.
func ImageScript(p, tag string) string {
	if !ValidTag(tag) {
		tag = ""
	}
	return fmt.Sprintf(`# @@image
p=$(printf '%%s' '%s' | base64 -d)
case "$p" in "~/"*) p="$HOME/${p#\~/}" ;; esac
if [ ! -f "$p" ] || [ ! -r "$p" ]; then echo missing; exit 0; fi
tag="$(stat -L -c %%s -- "$p")-$(stat -L -c %%Y -- "$p")"
echo "$tag"
if [ "$tag" = '%s' ]; then echo same; exit 0; fi
if [ "$(stat -L -c %%s -- "$p")" -gt %d ]; then echo large; exit 0; fi
echo data
base64 -w0 -- "$p"
`, base64.StdEncoding.EncodeToString([]byte(p)), tag, MaxImage)
}

// ParseImage reads ImageScript's output.
func ParseImage(out string) (Image, error) {
	lines := strings.SplitN(out, "\n", 3)
	if strings.TrimSpace(lines[0]) == "missing" {
		return Image{}, ErrNoImage
	}
	if len(lines) < 2 || !ValidTag(strings.TrimSpace(lines[0])) {
		return Image{}, fmt.Errorf("unexpected answer reading the image: %q", imageAnswer(out))
	}
	img := Image{Tag: strings.TrimSpace(lines[0])}
	switch strings.TrimSpace(lines[1]) {
	case "same":
		img.Same = true
		return img, nil
	case "large":
		return Image{}, ErrLargeImage
	case "data":
		if len(lines) < 3 {
			return Image{}, errors.New("the image came back empty")
		}
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[2]))
		if err != nil {
			return Image{}, fmt.Errorf("the image came back garbled: %w", err)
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
