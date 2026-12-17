// This file turns an uploaded PDF into plain text for a chat. The reading
// itself (caps, time limit, panic recovery) lives in internal/docconv, which
// the Library also uses; this file only gives its errors chat-specific text.
package attachments

import (
	"context"
	"errors"

	"falco/internal/docconv"
)

// ErrNoText means the PDF has no readable text layer (for example a scan).
var ErrNoText = errors.New("this PDF has no readable text; attach its pages as images instead")

// ErrBadPDF means the file could not be read as a PDF.
var ErrBadPDF = errors.New("could not read this PDF; it may be damaged or password protected")

// ExtractPDF returns the text of a PDF and its page count. Pages are
// separated by a "--- page N ---" line so the agent can cite them. Text past
// the size cap is cut. A file that is not a PDF is refused.
func ExtractPDF(ctx context.Context, data []byte) (string, int, error) {
	if f, err := docconv.Detect(data); err != nil || f != docconv.PDF {
		return "", 0, ErrBadPDF
	}
	res, err := docconv.Convert(ctx, data)
	switch {
	case errors.Is(err, docconv.ErrNoText):
		return "", 0, ErrNoText
	case err != nil:
		return "", 0, ErrBadPDF
	}
	return res.Text, res.Units, nil
}
