package llm

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/GetStream/Vision-Agents/acceleration/internal/quote"
	"github.com/GetStream/Vision-Agents/acceleration/internal/stack"
)

const (
	// ModalityImage is an input kind a model may accept besides text.
	ModalityImage = "image"

	// OmittedImage replaces an image a model cannot see, so a conversation that fails over
	// to a text-only model still has something to say about the turn.
	OmittedImage = "[image omitted: model does not accept images]"
)

// ErrInvalidImage is an image whose bytes are not a format a model takes. The caller sent
// it, so the caller is told.
var ErrInvalidImage = errors.New("the image must be a JPEG, PNG, WebP or GIF")

// TextParts is a tool result or a turn that is only words.
func TextParts(text string) []ContentPart {
	if text == "" {
		return nil
	}
	return []ContentPart{{Text: text}}
}

// TextOf concatenates the text of parts, which is what an event that cannot carry images
// reports.
func TextOf(parts []ContentPart) string {
	var b strings.Builder
	for _, part := range parts {
		if part.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(part.Text)
	}
	return b.String()
}

// HasImage reports whether any message carries an image part.
func HasImage(messages []Message) bool {
	for _, message := range messages {
		if message.HasImage() {
			return true
		}
	}
	return false
}

// HasImage reports whether this turn carries an image part.
func (m Message) HasImage() bool {
	for _, part := range m.Parts {
		if part.Image != nil {
			return true
		}
	}
	return false
}

// HasImage reports whether the request's input carries an image part.
func (p ResponseParams) HasImage() bool {
	return HasImage(p.Input)
}

// DataURI is the image as a data URI, which is the wire form sockets and chat-completions
// providers speak.
func (p ImagePart) DataURI() string {
	if p.URL != "" {
		return p.URL
	}
	mime := p.MIME
	if mime == "" {
		mime = "image/jpeg"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
}

// ParseDataURI reads a data URI into an ImagePart. URL sources are refused: frames are
// local bytes, and a URL the upstream cannot fetch would be a 400 halfway through a call.
func ParseDataURI(value string) (ImagePart, error) {
	if !strings.HasPrefix(value, "data:") {
		return ImagePart{}, stack.Wrap(errors.New("the image must be a data URI"))
	}
	rest := strings.TrimPrefix(value, "data:")
	mime, encoded, found := strings.Cut(rest, ";base64,")
	if !found {
		return ImagePart{}, stack.Wrap(errors.New("the data URI of the image must be base64 encoded"))
	}
	if mime == "" {
		return ImagePart{}, stack.Wrap(errors.New("the data URI of the image must have a media type"))
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return ImagePart{}, stack.Wrap(errors.New("the data of the image must be correct base64"))
	}
	if len(raw) == 0 {
		return ImagePart{}, stack.Wrap(errors.New("the data URI of the image has no data"))
	}
	return ImagePart{MIME: mime, Data: raw}, nil
}

// OmitImages replaces every image with OmittedImage, which is what a text-only model is
// given instead of bytes it cannot see.
func OmitImages(messages []Message) []Message {
	if !HasImage(messages) {
		return messages
	}
	out := append([]Message(nil), messages...)
	for i := range out {
		if out[i].HasImage() {
			out[i] = omitMessageImages(out[i], OmittedImage)
		}
	}
	return out
}

func omitMessageImages(message Message, placeholder string) Message {
	parts := make([]ContentPart, 0, len(message.Parts))
	replaced := false
	for _, part := range message.Parts {
		if part.Image == nil {
			parts = append(parts, part)
			continue
		}
		if !replaced {
			parts = append(parts, ContentPart{Text: placeholder})
			replaced = true
		}
	}
	message.Parts = parts
	return message
}

// SameMessage reports whether two turns are the same, including image bytes. Prompt-cache
// resume compares this way: an image that changed is a different conversation.
func SameMessage(a, b Message) bool {
	if a.Role != b.Role || a.Content != b.Content || a.ToolCallID != b.ToolCallID ||
		len(a.ToolCalls) != len(b.ToolCalls) || len(a.Parts) != len(b.Parts) {
		return false
	}
	for i, call := range a.ToolCalls {
		if call != b.ToolCalls[i] {
			return false
		}
	}
	for i, part := range a.Parts {
		if !samePart(part, b.Parts[i]) {
			return false
		}
	}
	return true
}

func samePart(a, b ContentPart) bool {
	if a.Text != b.Text {
		return false
	}
	if (a.Image == nil) != (b.Image == nil) {
		return false
	}
	if a.Image == nil {
		return true
	}
	return a.Image.URL == b.Image.URL && a.Image.MIME == b.Image.MIME && a.Image.Detail == b.Image.Detail &&
		bytes.Equal(a.Image.Data, b.Image.Data)
}

// Validate checks image sources before they reach a provider. For bytes it detects the
// real format and sets the label from it, ignoring the label the caller sent. Bytes that
// are not an image are refused here, because the provider would fail on them later.
func (p *ImagePart) Validate() error {
	if (p.URL == "") == (len(p.Data) == 0) {
		return stack.Wrap(errors.New("the image must have exactly one of URL and data"))
	}
	if p.Detail != "" && p.Detail != "auto" && p.Detail != "low" && p.Detail != "high" {
		return stack.Wrap(fmt.Errorf(`the image detail %q must be "auto", "low" or "high"`, quote.Value(p.Detail)))
	}
	if p.URL != "" {
		source, err := url.Parse(p.URL)
		if err != nil || (source.Scheme != "https" && source.Scheme != "http") || source.Hostname() == "" || source.User != nil {
			return stack.Wrap(errors.New("the image URL must be an absolute HTTP or HTTPS URL with no user name or password"))
		}
	} else {
		format := http.DetectContentType(p.Data)
		if !ImageFormat(format) {
			return stack.Wrap(ErrInvalidImage)
		}
		// Assigned only when it differs: an image already checked is shared with readers on
		// other goroutines, and a second check must not write to it.
		if p.MIME != format {
			if p.MIME != "" && relabelLogged.Due() {
				slog.Debug("an image was sent under a label that is not its format", "label", labelPrefix(p.MIME), "format", format)
			}
			p.MIME = format
		}
	}
	return nil
}

// ImageFormat reports whether mime, as http.DetectContentType names it, is a format a model takes.
func ImageFormat(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
		return true
	}
	return false
}

// labelPrefix keeps a logged label short: the caller writes it, and nothing limits its length.
func labelPrefix(label string) string {
	const most = 40
	if len(label) <= most {
		return label
	}
	return quote.CutAtRune(label, most)
}

// relabelLogged bounds the line about a wrong label: a client that labels every video frame
// wrong would otherwise log one per frame.
var relabelLogged = &minuteGate{}

// minuteGate opens at most once a minute.
type minuteGate struct{ last atomic.Int64 }

func (g *minuteGate) Due() bool {
	now := time.Now().UnixNano()
	last := g.last.Load()
	return now-last >= int64(time.Minute) && g.last.CompareAndSwap(last, now)
}
