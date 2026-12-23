package plugin

// The text rules moved to pkg/posttext; these names keep the plugin's call
// sites unchanged.

import (
	"github.com/quantumwake/parley/pkg/event"
	"github.com/quantumwake/parley/pkg/posttext"
)

const maxFieldRunes = posttext.MaxFieldRunes

func isOpener(r rune) bool                    { return posttext.IsOpener(r) }
func plainLine(s string) string               { return posttext.PlainLine(s) }
func cleanField(s string) string              { return posttext.CleanField(s) }
func cleanMax(s string, max int) string       { return posttext.CleanMax(s, max) }
func shortSession(id string) string           { return posttext.ShortSession(id) }
func firstLine(text string, limit int) string { return posttext.FirstLine(text, limit) }
func recipients(e event.Event) []string       { return posttext.Recipients(e) }
func speakerOf(e event.Event) string          { return posttext.SpeakerOf(e) }
func toEveryone(to string) bool               { return posttext.ToEveryone(to) }
