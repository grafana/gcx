package pages

import (
	"errors"
	"path"
	"slices"
	"strings"
)

// imageExtensions are the binary files gcx pushes, in base64. Every other file
// must be UTF-8 text.
var imageExtensions = []string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif"} //nolint:gochecknoglobals // A fixed list.

// maxImageBytes bounds one image so its base64 write fits
// maxImageOperationBytes.
const maxImageBytes = 1400 << 10

// maxImageOperationBytes bounds an encoded write of images. Every Assistant
// that takes base64 files takes operations up to 2 MiB.
const maxImageOperationBytes = 2 << 20

// errImagesUnsupported reports an Assistant that refused a base64 file. It
// refused the write before running it, so nothing was written.
var errImagesUnsupported = errors.New("this stack's Grafana Assistant can't take image files yet. Use an SVG, or attach the image in the page's Assistant chat in Grafana")

// isImage reports whether gcx pushes the file as a binary image.
func isImage(name string) bool {
	return slices.Contains(imageExtensions, strings.ToLower(path.Ext(name)))
}
