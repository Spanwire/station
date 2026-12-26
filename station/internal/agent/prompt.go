package agent

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Spanwire/station/station/internal/run"
)

// contentBlock is a block of a prompt: a text, or an image with its format and its data in base64. Nothing else of a
// block is relayed (ADR 0040): an image's uri could name a path or an address for the agent to read.
type contentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	Data     string `json:"data,omitempty"`
}

const (
	blockText  = "text"
	blockImage = "image"
)

// PromptParams are a session/prompt's params as the station sends them: text and image blocks only.
type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []contentBlock `json:"prompt"`
}

// TextPrompt is a prompt of one text block.
func TextPrompt(sessionID, text string) PromptParams {
	return PromptParams{SessionID: sessionID, Prompt: []contentBlock{{Type: blockText, Text: text}}}
}

// Text is the prompt's text, its text blocks joined.
func (p PromptParams) Text() string {
	var parts []string
	for _, b := range p.Prompt {
		if b.Type == blockText {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// ImageTaker is a session that knows whether its agent takes images in a prompt: what the agent's initialize said
// (promptCapabilities.image). A session taken over after a restart (Attach) doesn't know it; the registry does.
type ImageTaker interface{ TakesImages() bool }

// TakesImages says whether the agent of a session just started or resumed takes images in a prompt.
func TakesImages(s Session) bool {
	t, ok := s.(ImageTaker)
	return ok && t.TakesImages()
}

// TextOnly is an agent that may be set up for a model that takes no images, whatever the agent says in initialize.
type TextOnly interface{ TextOnly() bool }

// IsTextOnly says whether a's model is set to take text only.
func IsTextOnly(a Agent) bool {
	t, ok := a.(TextOnly)
	return ok && t.TextOnly()
}

// IsPersonImage says whether a session/update's update is an image of a person's message, which is never cut: half an
// image is none.
func IsPersonImage(update map[string]any) bool {
	content, _ := update["content"].(map[string]any)
	return update["sessionUpdate"] == "user_message_chunk" && content["type"] == blockImage
}

// promptBlocks are the blocks relayed of a prompt: its texts and images, checked and rebuilt, in their order. An empty
// text beside an image is left out.
func (f Filter) promptBlocks(blocks []contentBlock) ([]contentBlock, error) {
	n := 0
	out := make([]contentBlock, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case blockText:
			if err := f.CheckPromptText(b.Text); err != nil {
				return nil, err
			}
			if b.Text != "" {
				n += utf8.RuneCountInString(b.Text)
				out = append(out, contentBlock{Type: blockText, Text: b.Text})
			}
		case blockImage:
			if err := f.checkImage(b); err != nil {
				return nil, err
			}
			out = append(out, contentBlock{Type: blockImage, MimeType: b.MimeType, Data: b.Data})
		default:
			return nil, refuse("a prompt may hold only text and images, not %q", b.Type)
		}
	}
	if n > run.MaxText {
		return nil, refuse("the prompt has %d characters; the most a station passes on is %d", n, run.MaxText)
	}
	if len(out) == 0 {
		return nil, refuse("an empty prompt")
	}
	return out, nil
}

// imageType is an image's media type, without parameters.
var imageType = regexp.MustCompile(`^image/[a-z0-9][a-z0-9.+-]{0,60}$`)

// checkImage refuses an image the session's agent doesn't take, and a block that is no image in base64.
func (f Filter) checkImage(b contentBlock) error {
	if !f.Images {
		return refuse("this session's agent takes no images; send the prompt without them")
	}
	if !imageType.MatchString(b.MimeType) {
		return refuse("%.100q is not an image's format", b.MimeType)
	}
	if b.Data == "" {
		return refuse("an image has no data")
	}
	if _, err := base64.StdEncoding.DecodeString(b.Data); err != nil {
		return refuse("an image's data is not base64")
	}
	return nil
}
