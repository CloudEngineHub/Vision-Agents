package channelbridge

import "testing"

// Defect: staff's "Yes, it is **available**!" reached the phone as "*available*", asterisks and
// all: WhatsApp bolds *x* and shows the outer pair. Chat's markdown is sent as WhatsApp's.
func TestStaffMarkdownIsSentAsWhatsAppFormatting(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ in, want string }{
		"bold":                  {"Yes, it is **available**!", "Yes, it is *available*!"},
		"bold underscores":      {"Yes, it is __available__!", "Yes, it is *available*!"},
		"italic asterisk":       {"it is *maybe* fine", "it is _maybe_ fine"},
		"italic underscore":     {"it is _maybe_ fine", "it is _maybe_ fine"},
		"bold and italic":       {"**sale** ends *today*", "*sale* ends _today_"},
		"strikethrough":         {"~~$20~~ $15", "~$20~ $15"},
		"link":                  {"see [our page](https://example.com/a?b=1)", "see our page (https://example.com/a?b=1)"},
		"code span kept":        {"run `**not bold**` now", "run `**not bold**` now"},
		"code block kept":       {"```\n**x** [a](b)\n```\n**y**", "```\n**x** [a](b)\n```\n*y*"},
		"list kept":             {"* one\n* two\n- three", "* one\n* two\n- three"},
		"list item with italic": {"* one *two*", "* one _two_"},
		"plain":                 {"Hello there", "Hello there"},
		"lone asterisk":         {"5 * 3 = 15", "5 * 3 = 15"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := whatsAppFormat(c.in); got != c.want {
				t.Errorf("whatsAppFormat(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}
