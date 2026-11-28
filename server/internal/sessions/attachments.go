package sessions

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/oldsj/mainloop/server/internal/kagent"
	"github.com/oldsj/mainloop/server/internal/sessionfiles"
)

// attachedFile is a file the owner attached to a message, as the turn is built.
type attachedFile struct {
	Name, MediaType string
	Data            []byte
}

// withFiles adds the owner's files to a turn's text. A small text file is put into the text
// between marker lines, so the agent reads it whatever its harness does with a file part. A PDF, a
// larger text file or one that is not valid UTF-8 is sent as an A2A file part, and the text only
// names it. Either way the text says what was attached, so the agent knows the owner meant to send it.
func withFiles(text string, files []attachedFile) (string, []kagent.FileAttachment) {
	if len(files) == 0 {
		return text, nil
	}
	var b strings.Builder
	b.WriteString(text)
	var parts []kagent.FileAttachment
	for _, f := range files {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		desc := fmt.Sprintf("%s (%s, %d bytes)", f.Name, f.MediaType, len(f.Data))
		if sessionfiles.IsText(f.MediaType) && len(f.Data) <= sessionfiles.InlineTextBytes && utf8.Valid(f.Data) {
			fmt.Fprintf(&b, "[The owner attached a file: %s]\n%s\n[End of attached file %s]", desc, f.Data, f.Name)
			continue
		}
		fmt.Fprintf(&b, "[The owner attached a file: %s, sent as a file part of this message]", desc)
		parts = append(parts, kagent.FileAttachment{Name: f.Name, Data: f.Data, MediaType: f.MediaType})
	}
	return b.String(), parts
}
