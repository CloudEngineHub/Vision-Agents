package channelbridge

import "testing"

// Defect: staff read "Not delivered to WhatsApp (error 10)." and could not tell why. Each common
// code of Meta's says why in a few words; an unknown one gives the code alone.
func TestAFailedStaffMessageSaysWhyInWords(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		code int
		want string
	}{
		"window closed":       {131047, "Not delivered to WhatsApp: the 24-hour reply window has closed."},
		"undeliverable":       {131026, "Not delivered to WhatsApp: this number can't receive WhatsApp messages (not on WhatsApp, an outdated app, or WhatsApp's terms not accepted)."},
		"not an allowed test": {131030, "Not delivered to WhatsApp: this number isn't one of the business's allowed test recipients."},
		"ecosystem limit":     {131049, "Not delivered to WhatsApp: WhatsApp held it back to limit the messages this person gets."},
		"marketing stopped":   {131050, "Not delivered to WhatsApp: this person has stopped marketing messages from the business."},
		"unsupported type":    {131051, "Not delivered to WhatsApp: this kind of message isn't supported."},
		"media download":      {131052, "Not delivered to WhatsApp: the attachment couldn't be downloaded."},
		"media upload":        {131053, "Not delivered to WhatsApp: the attachment couldn't be sent (too large or unsupported)."},
		"pair rate limit":     {131056, "Not delivered to WhatsApp: too many messages were sent to this person in a short time."},
		"throughput":          {130429, "Not delivered to WhatsApp: the business number is sending too many messages right now."},
		"unknown at Meta":     {131000, "Not delivered to WhatsApp: something went wrong at WhatsApp."},
		"account restricted":  {368, "Not delivered to WhatsApp: the business's WhatsApp account is restricted."},
		"account locked":      {131031, "Not delivered to WhatsApp: the business's WhatsApp account is restricted."},
		"permission":          {10, "Not delivered to WhatsApp: the business's WhatsApp setup is missing a permission."},
		"no access":           {200, "Not delivered to WhatsApp: the business's WhatsApp setup is missing a permission."},
		"invalid parameter":   {100, "Not delivered to WhatsApp: WhatsApp refused the message as invalid."},
		"unknown":             {132999, "Not delivered to WhatsApp (error 132999)."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := failureText(c.code); got != c.want {
				t.Errorf("failureText(%d) = %q, want %q", c.code, got, c.want)
			}
		})
	}
}
