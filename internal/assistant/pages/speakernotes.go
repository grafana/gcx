package pages

import (
	"fmt"
	"regexp"
	"slices"
	"unicode/utf8"
)

const (
	// MaxNoteSlides is how many slides one request, and one page, can hold
	// notes for.
	MaxNoteSlides = 200
	// MaxNoteLength is the longest note for one slide, in characters.
	MaxNoteLength = 4000
)

var slideIDPattern = regexp.MustCompile(`^[\w.-]{1,64}$`) //nolint:gochecknoglobals // Compiled once; the Pages API's slide ID format.

// ValidateSpeakerNotes checks notes against the limits the Pages API
// enforces, so a request fails before it is sent, naming the slide.
func ValidateSpeakerNotes(notes map[string]string) error {
	if len(notes) > MaxNoteSlides {
		return fmt.Errorf("%d slides have notes; a page holds at most %d", len(notes), MaxNoteSlides)
	}
	ids := make([]string, 0, len(notes))
	for id := range notes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if !slideIDPattern.MatchString(id) {
			return fmt.Errorf("slide ID %q is not valid: use 1 to 64 letters, digits, underscores, dots or hyphens", id)
		}
		if n := utf8.RuneCountInString(notes[id]); n > MaxNoteLength {
			return fmt.Errorf("the notes for slide %q are %d characters; the limit is %d", id, n, MaxNoteLength)
		}
	}
	return nil
}
