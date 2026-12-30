package channelbridge

import (
	"regexp"
	"strings"
)

// WhatsApp's formatting (https://faq.whatsapp.com/539178204879377): *bold*, _italic_,
// ~strikethrough~, `code` and ```block```. Chat staff write CommonMark.
var (
	markdownCode   = regexp.MustCompile("```[\\s\\S]*?```|`[^`\n]+`")
	markdownLink   = regexp.MustCompile(`\[([^\]\n]+)\]\(([^)\s]+)\)`)
	markdownBold   = regexp.MustCompile(`\*\*([^*\n]+?)\*\*|__([^_\n]+?)__`)
	markdownItalic = regexp.MustCompile(`\*([^*\s][^*\n]*?)\*`)
	markdownStrike = regexp.MustCompile(`~~([^~\n]+?)~~`)
)

// boldMark stands for WhatsApp's bold * while the italic *x* is rewritten, so the two are not
// confused.
const boldMark = "\x00"

// whatsAppFormat rewrites a staff message's markdown as WhatsApp's formatting, leaving code spans
// and blocks, and lists, as they are: **x** and __x__ bold as *x*, *x* italic as _x_, ~~x~~ as
// ~x~, and a link [t](u) as "t (u)".
func whatsAppFormat(text string) string {
	var out strings.Builder
	last := 0
	for _, code := range markdownCode.FindAllStringIndex(text, -1) {
		out.WriteString(whatsAppProse(text[last:code[0]]))
		out.WriteString(text[code[0]:code[1]])
		last = code[1]
	}
	out.WriteString(whatsAppProse(text[last:]))
	return out.String()
}

// whatsAppProse is whatsAppFormat of text with no code in it.
func whatsAppProse(text string) string {
	text = markdownLink.ReplaceAllString(text, "$1 ($2)")
	text = markdownBold.ReplaceAllString(text, boldMark+"$1$2"+boldMark)
	text = markdownItalic.ReplaceAllString(text, "_${1}_")
	text = markdownStrike.ReplaceAllString(text, "~$1~")
	return strings.ReplaceAll(text, boldMark, "*")
}
