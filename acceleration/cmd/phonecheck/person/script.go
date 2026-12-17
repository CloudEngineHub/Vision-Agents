package person

import (
	"fmt"
	"time"
)

const markerSentence = "This is a phonecheck test call."

// DialScript is the person's side of an inbound call: a pause, the marker, any keys, then
// silence for the talk time so the router's session stays up. Twilio's TwiML and Telnyx's
// TeXML take the same verbs.
func DialScript(talk time.Duration, digits string) string {
	var keys string
	if digits != "" {
		keys = fmt.Sprintf(`<Play digits="%s"/>`, digits)
	}
	return fmt.Sprintf(`<Response><Pause length="5"/><Say>%s</Say>%s<Pause length="%d"/><Hangup/></Response>`,
		markerSentence, keys, int(talk.Seconds()))
}
