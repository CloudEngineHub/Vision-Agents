package channelbridge

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// A text past the limit is cut at a line break, else a space, else at the limit, never inside a
// character, and the parts join back to the text.
func TestSplitTextCutsAtABoundaryAndKeepsEveryCharacter(t *testing.T) {
	short := "fits"
	require.Equal(t, []string{short}, splitText(short, 10))

	lines := "aaaa\nbbbb cccc dddd"
	require.Equal(t, []string{"aaaa\n", "bbbb cccc ", "dddd"}, splitText(lines, 10))

	emoji := strings.Repeat("😀", 25)
	parts := splitText(emoji, 10)
	require.Equal(t, []string{strings.Repeat("😀", 10), strings.Repeat("😀", 10), strings.Repeat("😀", 5)}, parts)

	long := strings.Repeat("word ", 2000) + strings.Repeat("x", 5000)
	parts = splitText(long, whatsAppTextLimit)
	require.Equal(t, long, strings.Join(parts, ""))
	for _, part := range parts {
		require.LessOrEqual(t, utf8.RuneCountInString(part), whatsAppTextLimit)
		require.True(t, utf8.ValidString(part))
	}
}
