package agent

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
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

// imagePath finds tokens ending in an image extension. A token stops at
// whitespace, quotes, backticks and markdown's brackets, so it finds the
// path in `![shot](/tmp/a.png)`, “/tmp/a.png” or `/tmp/a.png` alike.
var imagePath = regexp.MustCompile("(?i)[^\\s`\"'()<>\\[\\]{}*|,;]+\\.(?:png|jpe?g|gif|webp)")

// ReplyImages lists the image files a reply names, in the order they first
// appear. They may be absolute, relative to the workspace or start with ~/.
// URLs are left out; clients already show those as links.
func ReplyImages(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range imagePath.FindAllStringIndex(text, -1) {
		// The extension must end the word: not "a.png2" or "a.pngs".
		if m[1] < len(text) {
			if c := text[m[1]]; c == '_' || c == '-' || c == '/' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') {
				continue
			}
		}
		p := strings.TrimPrefix(text[m[0]:m[1]], "file://")
		if strings.Contains(p, "://") || strings.HasPrefix(strings.ToLower(p), "data:") || strings.Contains(p, "\x00") {
			continue
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
		if len(out) == maxReplyImages {
			break
		}
	}
	return out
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
