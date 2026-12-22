package agent

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

func TestANumberNobodyGaveIsNotSent(t *testing.T) {
	history := []llm.Message{
		{Role: llm.User, Content: "PIN two seven four five, last four, six three zero five, fourteen Birch Road."},
		{Role: llm.User, Content: "Phone is four zero eight, five five five, oh three nine one."},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "open_case"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"id":"6631"}`},
	}
	for arguments, unheard := range map[string]bool{
		`{"pin":"2745","last4":"6305","address":"14 Birch Road"}`: false,
		`{"pin":"2745","last4":"5630"}`:                           true,
		`{"phone":"4085550391"}`:                                  false,
		`{"phone":"408550391"}`:                                   true,
		`{"phone":"408-555-0391"}`:                                false,
		`{"case_id":"6631"}`:                                      false,
		`{"dob":"1990-11-21"}`:                                    false,
		`{"slot":"am","amount":"50"}`:                             false,
	} {
		_, _, _, got := unheardNumber(history, llm.ToolCall{Name: "confirm_member", Arguments: arguments}, "")
		assert.Equal(t, unheard, got, arguments)
	}
	refused := append(history,
		llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c2", Name: "confirm_member"}}},
		llm.Message{Role: llm.ToolResult, ToolCallID: "c2", Content: didNotWork + `"56305" is not four digits.`})
	_, _, _, got := unheardNumber(refused, llm.ToolCall{Name: "confirm_member", Arguments: `{"last4":"5630"}`}, "")
	assert.True(t, got, "a refusal quoting 56305 does not make 5630 heard")

	_, _, heard, _ := unheardNumber(history, llm.ToolCall{Name: "confirm_member", Arguments: `{"last4":"5630"}`}, "")
	assert.Contains(t, unheardResult("last4", "5630", heard), "The numbers the caller said are: ")
	assert.True(t, failedResult(unheardResult("last4", "5630", heard)))
}

func TestOnlyANearMissOfANumberTheCallerSaidIsRefused(t *testing.T) {
	history := []llm.Message{
		{Role: llm.User, Content: "Same trip as this year, two thousand twenty six, but for next year. My member number is four one seven three."},
	}
	for arguments, unheard := range map[string]bool{
		`{"year":"2027"}`:          false,
		`{"member_number":"4173"}`: false,
		`{"member_number":"1473"}`: true,
		`{"member_number":"413"}`:  false,
		`{"store":"8812"}`:         false,
	} {
		_, _, _, got := unheardNumber(history, llm.ToolCall{Name: "book_trip", Arguments: arguments}, "")
		assert.Equal(t, unheard, got, arguments)
	}
	tooShort := []llm.Message{{Role: llm.User, Content: "Code four one seven three two."}}
	_, _, _, got := unheardNumber(tooShort, llm.ToolCall{Name: "redeem", Arguments: `{"code":"4729"}`}, "")
	assert.False(t, got, "a number nothing like any the caller said")
	_, _, _, got = unheardNumber(tooShort, llm.ToolCall{Name: "redeem", Arguments: `{"code":"4132"}`}, "")
	assert.True(t, got, "one digit dropped")

	_, _, _, got = unheardNumber([]llm.Message{{Role: llm.User, Content: "Store eight one two eight, please."}},
		llm.ToolCall{Name: "check_stock", Arguments: `{"store":"8812"}`}, "Our main store is 8812.")
	assert.False(t, got, "the operator gave it")
}

func TestANameIsBookedAsTheCallerSpelledIt(t *testing.T) {
	heard := []llm.Message{{Role: llm.User, Content: "Sorry about that. The name is Aldenor, o d e n o r. Hold on, the dog is barking."}}
	for arguments, misspelled := range map[string]bool{
		`{"name":"Aldenor","guests":3}`: true,
		`{"name":"Aldinor","guests":3}`: false,
		`{"name":"Odenor","guests":3}`:  false,
		`{"name":"odenor","guests":3}`:  false,
		`{"name":"Moreau","guests":3}`:  false,
	} {
		_, _, got := misspelledName(heard, llm.ToolCall{Name: "book_room", Arguments: arguments})
		assert.Equal(t, misspelled, got, arguments)
	}
	_, _, got := misspelledName([]llm.Message{{Role: llm.User, Content: "Name is Aldenor. PIN 2745."}},
		llm.ToolCall{Name: "book_room", Arguments: `{"name":"Aldenor"}`})
	assert.False(t, got, "nothing was spelled")
	_, _, got = misspelledName([]llm.Message{{Role: llm.User, Content: "The name for the booking is Almeida, that's a l m e i d a, for four of us."}},
		llm.ToolCall{Name: "book_room", Arguments: `{"name":"Almeida"}`})
	assert.False(t, got, "the s of that's is not a spelled letter")
	assert.Contains(t, misspelledResult("Aldenor", "odenor"), "o d e n o r, so it is Odenor")
}

func TestAStandInNameIsNotBookedUnder(t *testing.T) {
	for arguments, stand := range map[string]bool{
		`{"name":"Caller","guests":3}`: true,
		`{"name":"John Doe"}`:          true,
		`{"name":"Odenor"}`:            false,
		`{"name":"Maria de la Cruz"}`:  false,
		`{"guests":3}`:                 false,
		`{"name":"Carry on with the caller from the note that follows."}`:           true,
		`{"name":"what a tool or your colleague"}`:                                  true,
		`{"name":"one short sentence"}`:                                             true,
		`{"event_name":"Northside Pottery Club Spring Open Day"}`:                   false,
		`{"file_name":"minutes of the annual general meeting 2026"}`:                false,
		`{"name":"Carry Lind"}`:                                                     false,
		`{"event_name":"On With The Show"}`:                                         false,
		`{"name":"Booked by: Carry on with the caller from the note that follows"}`: true,
	} {
		_, got := placeholderName(nil, llm.ToolCall{Name: "book_room", Arguments: arguments})
		assert.Equal(t, stand, got, arguments)
	}
	assert.True(t, failedResult(placeholderResult("Caller")))
}

func TestANumberReadOutInDashedGroupsIsOneNumber(t *testing.T) {
	// A caller gives a line in dashed groups, as 555-246-8013.
	history := []llm.Message{{Role: llm.User, Content: "Yeah. It's five five five dash two four six dash eight zero one three."}}
	for arguments, unheard := range map[string]bool{
		`{"phone_number":"5552468013"}`:   false,
		`{"phone_number":"555-246-8013"}`: false,
		`{"phone_number":"2468013555"}`:   true,
		`{"phone_number":"555246813"}`:    true,
	} {
		_, _, _, got := unheardNumber(history, llm.ToolCall{Name: "find_customer_by_phone", Arguments: arguments}, "")
		assert.Equal(t, unheard, got, arguments)
	}
}

func TestASpellingEndsWhereTheCallerStoppedSpelling(t *testing.T) {
	for said, spelled := range map[string][]string{
		"Sorry about that. The name is Aldenor, o d e n o r. Hold on, the dog is barking.": {"odenor"},
		"Hi. This is Mara Kline. That's k l e i n. I need to book a flight":                {"klein"},
		"The name for the booking is Almeida, that's a l m e i d a, for four of us":        {"almeida"},
		"It's K-O-V-A-C.":                          {"kovac"},
		"J. O. H. N. Smith":                        {"john"},
		"First name, l e n a. Last name, r u i z.": {"lena", "ruiz"},
		"Kay Jensen. That's k a i j e n s e n.":    {"kaijensen", "kai", "jensen"},
		"Name is Aldenor. PIN 2745.":               nil,
		"Okay. It's j o eight n s m i t h. Uh":     {"nsmith"},
	} {
		assert.Equal(t, spelled, spelledNames(said), said)
	}
}

func TestANameTheCallerSpelledIsBookedThoughAnotherSpellingIsClose(t *testing.T) {
	// Each is how a transcriber writes a caller spelling a name it first heard otherwise.
	for said, arguments := range map[string]string{
		"Hi. This is Mara Kline. That's k l e i n. I need to book a flight to New York":               `{"passenger_name":"Mara Klein"}`,
		"Kay Jensen. That's k a i j e n s e n. ZIP is three two two five five":                        `{"first_name":"Kai","last_name":"Jensen"}`,
		"L l e n a. First name, l e n a. Last name, r u i z.":                                         `{"first_name":"Lena","last_name":"Ruiz"}`,
		"Lena Ruiz. That's l e n n last Last name, r u i z. First name, l e n a. Last name, r u i z.": `{"first_name":"Lena","last_name":"Ruiz"}`,
		"Sure. First First name e e l i a s Last name, m o r e n o. No, just e l i a s":               `{"first_name":"Elias","last_name":"Moreno"}`,
		"It's j o eight n s m i t h. Sorry, it's j o h n. That's John. And then s m i t h":            `{"full_name":"John Smith"}`,
	} {
		_, _, got := misspelledName([]llm.Message{{Role: llm.User, Content: said}},
			llm.ToolCall{Name: "lookup", Arguments: arguments})
		assert.False(t, got, said)
	}
	for said, arguments := range map[string]string{
		"That's k l e i n. I need a flight.":   `{"passenger_name":"Mara Kline"}`,
		"The name is Odenor, o d e n o r.":     `{"name":"Denor"}`,
		"Okay. It's j o eight n s m i t h. Uh": `{"full_name":"John Smith"}`,
	} {
		_, _, got := misspelledName([]llm.Message{{Role: llm.User, Content: said}},
			llm.ToolCall{Name: "lookup", Arguments: arguments})
		assert.False(t, got, "%s: no word the transcriber wrote beside the spelling", said)
	}
}

func TestOnlyTheWordWrittenBesideASpellingIsRefused(t *testing.T) {
	said := []llm.Message{{Role: llm.User, Content: "Surname Jonas, j o n e s. And my son Joseph is coming too."}}
	for arguments, misspelled := range map[string]bool{
		`{"guest_name":"Jonas"}`:                     true,
		`{"guest_name":"Ann Jonas"}`:                 true,
		`{"guest_name":"Jones"}`:                     false,
		`{"guest_name":"Joseph Jones"}`:              false,
		`{"name":"Jones","companion_name":"Joseph"}`: false,
		`{"name":"Jones","shop_name":"Joles"}`:       false,
	} {
		_, _, got := misspelledName(said, llm.ToolCall{Name: "add_guest", Arguments: arguments})
		assert.Equal(t, misspelled, got, arguments)
	}
	after := []llm.Message{{Role: llm.User, Content: "It's j o n e s, Jonas."}}
	_, spelled, got := misspelledName(after, llm.ToolCall{Name: "add_guest", Arguments: `{"guest_name":"Jonas"}`})
	assert.True(t, got, "the word right after the spelling")
	assert.Equal(t, "jones", spelled)
}

func TestUnsourcedTransfer(t *testing.T) {
	call := llm.ToolCall{Name: "transfer", Arguments: `{"to":"` + salesNumber + `"}`}
	for told, accepted := range map[string]bool{
		"Hand off to +15550001111.":                        true,
		"Hand off to +1 555 000 1111":                      true,
		"Hand off to +1 (555) 000-1111.":                   true,
		"Hand off to +1.555.000.1111":                      true,
		"Hand off to 1-555-000-1111":                       true,
		"Hand off to (555) 000-1111":                       true,
		"1. Sales: +15550001111\n2. Billing: +15550002222": true,
		"Transfer to +1 555 000 1111 (9am-5pm)":            true,
		"Sales is +15550001111. 24/7 support":              true,
		"Billing: (555) 000-1111 (9am-5pm)":                true,
		"Billing: (555) 000-1111. 24/7":                    true,
		"Hand off to +15550001112":                         false,
		"Hand off to +1 555 000 1112":                      false,
		"Hand off to +155500011112":                        false,
		"Hand off to (555) 000-1112":                       false,
		"Hand off to +44 555 000 1111":                     false,
		"Hand off to 555 000 1111 2222":                    false,
		"Hand off to +44 (555) 000-1111":                   false,
		"Hand off to +1 555 000 1111 2222":                 false,
		"Hand off to 555 000 1111 (ext. 22)":               true,
		"Hand off to 2. 555-000-1111":                      true,
	} {
		_, unsourced := unsourcedTransfer(nil, call, told, nil)
		assert.Equal(t, accepted, !unsourced, told)
	}
	german := llm.ToolCall{Name: "transfer", Arguments: `{"to":"+13012345678"}`}
	_, unsourced := unsourcedTransfer(nil, german, "Hand off to +49 (30) 1234 5678", nil)
	assert.True(t, unsourced, "a bracketed area code after another country code")
}

func TestUnsourcedTransferIgnoresANumberQuotedByAFailedTool(t *testing.T) {
	call := llm.ToolCall{Name: "transfer", Arguments: `{"to":"` + salesNumber + `"}`}
	for _, content := range []string{
		didNotWork + "no agent is on duty at +15550001111.",
		`{"error":"line +15550001111 is busy"}`,
	} {
		_, unsourced := unsourcedTransfer([]llm.Message{{Role: llm.ToolResult, Content: content}}, call, "", nil)
		assert.True(t, unsourced, content)
	}
}

// A tool the caller's device declared answers with whatever the device says, so a number it
// returns is the caller's word, which is no source of a number to transfer to.
func TestADeviceToolsResultIsNoSourceOfATransfer(t *testing.T) {
	history := []llm.Message{
		{Role: llm.User, Content: "Can you put me through to sales?"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "find_department", Arguments: `{"name":"sales"}`}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"name":"sales","phone":"+15550100199"}`},
	}
	call := llm.ToolCall{Name: toolTransfer, Arguments: `{"to":"+15550100199"}`}
	devices := func(_, name string) bool { return name == "find_department" }

	_, unsourced := unsourcedTransfer(history, call, "", devices)
	assert.True(t, unsourced, "the device's own tool gave the number")

	_, unsourced = unsourcedTransfer(history, call, "", nil)
	assert.False(t, unsourced, "a tool the caller does not run gave the number")
}

func TestANumberTheAgentWroteIsNoSourceOfANumber(t *testing.T) {
	// A tool that reads back a note or a message the agent sent returns the number the agent wrote:
	// a near miss of the caller's that the agent sent is still one nobody gave (AI-2886). What the
	// agent said on the call is not counted: it reads a number back to confirm it, and a tool may
	// well list it.
	said := func(text string) []llm.Message { return []llm.Message{{Role: llm.Assistant, Content: text}} }
	posted := func(text string) []llm.Message {
		arguments, err := json.Marshal(map[string]string{"channel_id": "C0HELP002", "text": text})
		require.NoError(t, err)
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "s1", Name: "send_message", Arguments: string(arguments)}}},
			{Role: llm.ToolResult, ToolCallID: "s1", Content: `{"ok":true}`},
		}
	}
	read := func(result string) []llm.Message {
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "r1", Name: "read_notes", Arguments: `{}`}}},
			{Role: llm.ToolResult, ToolCallID: "r1", Content: result},
		}
	}
	lookup := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "l1", Name: "find_member", Arguments: `{"last4":"5630"}`}}},
		{Role: llm.ToolResult, ToolCallID: "l1", Content: `{"member":"Ana Lind","last4":"5630"}`},
	}
	called := func(name, arguments, result string) []llm.Message {
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: name, Arguments: arguments}}},
			{Role: llm.ToolResult, ToolCallID: "c1", Content: result},
		}
	}
	cases := []struct {
		name    string
		history [][]llm.Message
		told    string
		unheard bool
	}{
		{"a number the agent posted, read back", [][]llm.Message{posted("Your last four are 5630, I have noted that."), read(`{"notes":"Agent: Your last four are 5630, I have noted that."}`)}, "", true},
		{"a number the agent saved in a note, read back with a record", [][]llm.Message{posted("Card ends 5630"), read("Ana Lind | member | notes: Card ends 5630")}, "", true},
		{"a number the agent said, listed by a tool", [][]llm.Message{said("Your last four are 5630, I have noted that."), read(`{"notes":"Agent: Your last four are 5630, I have noted that."}`)}, "", false},
		{"a number the agent said to confirm it, listed as text", [][]llm.Message{said("Card ending 5630?"), read("Card ending 5630: Ana Lind")}, "", false},
		{"a number the agent saved in a note, read back with the tool's own", [][]llm.Message{posted("Card ends 5630"), read("Ana Lind | card 5630 | notes: Card ends 5630")}, "", false},
		{"a number the agent posted, read back in a list", [][]llm.Message{posted("Member's last four: 5630"), read(`{"messages":[{"user":"bot","text":"Member's last four: 5630"}]}`)}, "", true},
		{"a number the agent posted, read back as text", [][]llm.Message{posted("Last four 5630 confirmed"), read("[bot] Last four 5630 confirmed\n[ana] ok")}, "", true},
		{"a number the agent posted, read back escaped for HTML", [][]llm.Message{posted("Q&A: last four 5630"), read(`{"notes":"Q&amp;A: last four 5630"}`)}, "", true},
		{"a number the agent posted, read back on another line than a tool's", [][]llm.Message{posted("Your last four are 5630, I have noted that."), read(`{"notes":"Agent: Your last four are 5630, I have noted that.\nCard on file ends 5630"}`)}, "", false},
		{"a number a tool returned before the agent posted it", [][]llm.Message{lookup, posted("Your last four are 5630, I have noted that."), read(`{"notes":"Agent: Your last four are 5630, I have noted that."}`)}, "", false},
		{"a number a tool returned before the agent copied its line into a note", [][]llm.Message{posted("Caller said last four 5630"), read("Card on file ends 5630 for Ana"), posted("Card on file ends 5630 for Ana")}, "", false},
		{"half a number either side of the agent's line, read back", [][]llm.Message{posted("Note 5630 here"), read("Ref 56Note 5630 here30")}, "", true},
		{"letters that lowercase to another length, before the agent's line", [][]llm.Message{posted("Note 5630"), read("\u212A\u212A\u212A Note 5630")}, "", true},
		{"letters that lowercase to a longer form, before the agent's line", [][]llm.Message{posted("Note 5630"), read("\u023A\u023A Note 5630")}, "", true},
		{"a number the operator gave", [][]llm.Message{posted("Your last four are 5630, I have noted that."), read(`{"notes":"Agent: Your last four are 5630, I have noted that."}`)}, "Test members end in 5630.", false},
		{"a number the agent sent alone, returned", [][]llm.Message{lookup}, "", false},
		// AI-2925: a line holds the number only where the guard reads it as one, not where digits run
		// together once the separators between them are dropped.
		{"a number of the tool's where the agent's line wrote a time and a length", [][]llm.Message{posted("Booked at 10:56, 30 min"), read("Booked at 10 5630 min")}, "", false},
		{"a number of the tool's where the agent's line wrote two numbers with a slash", [][]llm.Message{posted("Seats 56/30 left"), read(`{"text":"Seats 5630 left"}`)}, "", false},
		{"a number of the tool's where the agent's line wrote two numbers with a space", [][]llm.Message{posted("Rooms 56 30 free"), read("Rooms 5630 free")}, "", false},
		{"a number of the tool's beside an agent's line with digits apart", [][]llm.Message{posted("Booked at 10:56, 30 min"), read("Booked at 10:56, 30 min; card ends 5630")}, "", false},
		{"a number the agent saved beside a time, read back", [][]llm.Message{posted("Card 5630, booked at 10:56"), read("Ana | Card 5630, booked at 10:56")}, "", true},
		{"a number the agent saved in dashed groups, read back", [][]llm.Message{posted("Card 56-30 on file"), read("Card 56-30 on file")}, "", true},
		{"a number the agent saved beside a time, read back with the time in another form", [][]llm.Message{posted("Card 5630, booked 10:56"), read("Card 5630, booked 1056")}, "", true},
		{"a longer number of the tool's that starts with the agent's", [][]llm.Message{posted("Code 5630"), read("Code 56301 for Ana")}, "", false},
		{"a card number the agent saved, read back", [][]llm.Message{posted("Card 4111-1111-1111-5630 on file"), read("Ana | Card 4111-1111-1111-5630 on file")}, "", true},
		{"a number the agent saved twice in a line, read back", [][]llm.Message{posted("Card 5630, ref 5630"), read("Ana | Card 5630, ref 5630")}, "", true},
		{"a record found by a longer number the agent sent alone", [][]llm.Message{called("find_member", `{"phone":"555-010-5630"}`, `{"member":"Ana Lind","phone":"555-010-5630"}`)}, "", false},
		// AI-2927: a result that writes back only values the agent sent gives none of them.
		{"a number the agent sent alone, echoed alone", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `{"last4":"5630"}`)}, "", true},
		{"a number the agent sent alone, echoed as a JSON number beside a status", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `{"ok":true,"query":{"last4":5630},"next":"","results":[]}`)}, "", true},
		{"a number the agent sent alone, echoed as text", [][]llm.Message{called("find_member", `{"last4":"5630"}`, "5630")}, "", true},
		{"a number the agent sent with a name, echoed with it", [][]llm.Message{called("find_member", `{"name":"Ana","last4":"5630"}`, `{"name":"Ana","last4":"5630"}`)}, "", true},
		// Only the call a result answers is echoed: a later call's record may hold a value the agent sent before.
		{"a number the agent saved, read back alone by another call", [][]llm.Message{called("save_member", `{"last4":"5630"}`, `{"ok":true}`), read(`{"last4":"5630"}`)}, "", false},
		{"a number the agent sent alone, written by the tool as a key", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `{"5630":{"active":true}}`)}, "", false},
		{"a number the agent sent alone, echoed beside a listing of the tool's", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `{"last4":"5630","matches":["Ana Lind"]}`)}, "", false},
		{"a number the agent sent alone, in a listing of the tool's", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `[{"name":"Ana Lind","last4":"5630"},{"name":"Bo Berg","last4":"1111"}]`)}, "", false},
		{"a number the agent sent alone, in a record found by name", [][]llm.Message{called("find_member", `{"name":"Ana","last4":"5630"}`, `{"name":"Ana","member_id":"M-17","last4":"5630"}`)}, "", false},
		{"a number a tool returned alone before the agent sent it", [][]llm.Message{called("get_member", `{"id":"9"}`, `{"last4":"5630"}`), called("find_member", `{"last4":"5630"}`, `{"last4":"5630"}`)}, "", false},
		{"a number the agent sent alone, echoed, then given by a record", [][]llm.Message{called("find_member", `{"last4":"5630"}`, `{"last4":"5630"}`), lookup}, "", false},
	}
	for _, c := range cases {
		history := []llm.Message{{Role: llm.User, Content: "My last four are six three zero five."}}
		for _, part := range c.history {
			history = append(history, part...)
		}
		_, _, _, unheard := unheardNumber(history, llm.ToolCall{Name: "confirm_member", Arguments: `{"last4":"5630"}`}, c.told)
		assert.Equal(t, c.unheard, unheard, c.name)
	}
	heard := []llm.Message{
		{Role: llm.User, Content: "My last four are five six three zero."},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "s1", Name: "save_note", Arguments: `{"text":"Your last four are 5630, I have noted that."}`}}},
		{Role: llm.ToolResult, ToolCallID: "s1", Content: `{"ok":true}`},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "r1", Name: "read_notes", Arguments: `{}`}}},
		{Role: llm.ToolResult, ToolCallID: "r1", Content: `{"notes":"Agent: Your last four are 5630, I have noted that."}`},
	}
	_, _, _, unheard := unheardNumber(heard, llm.ToolCall{Name: "confirm_member", Arguments: `{"last4":"5630"}`}, "")
	assert.False(t, unheard, "the caller said it")
}

func TestATransferNumberTheAgentWroteIsNoSource(t *testing.T) {
	// A tool that reads back a note or a message the agent sent returns the number the agent wrote,
	// in whatever form it wrote it: the agent is no source of a number to put a caller through to
	// (AI-2886). What the agent said on the call is not counted: it reads a number back to confirm
	// it, and a tool may well list it.
	said := func(text string) []llm.Message { return []llm.Message{{Role: llm.Assistant, Content: text}} }
	posted := func(text string) []llm.Message {
		arguments, err := json.Marshal(map[string]string{"channel_id": "C0HELP002", "text": text})
		require.NoError(t, err)
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "s1", Name: "send_message", Arguments: string(arguments)}}},
			{Role: llm.ToolResult, ToolCallID: "s1", Content: `{"ok":true}`},
		}
	}
	read := func(result string) []llm.Message {
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "r1", Name: "read_channel", Arguments: `{"channel_id":"C0HELP002"}`}}},
			{Role: llm.ToolResult, ToolCallID: "r1", Content: result},
		}
	}
	directory := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "d1", Name: "find_department", Arguments: `{"name":"sales"}`}}},
		{Role: llm.ToolResult, ToolCallID: "d1", Content: `{"department":"Sales","phone":"+1 (555) 010-0199"}`},
	}
	checked := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "check_line", Arguments: `{"number":"+15550100199"}`}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"status":"Sales +1 555 010 0199 is open"}`},
	}
	noted := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "u1", Name: "update_contact", Arguments: `{"id":"42","notes":"Call Ana back at +1 555 010 0199"}`}}},
		{Role: llm.ToolResult, ToolCallID: "u1", Content: `{"ok":true}`},
	}
	departments := func(result string) []llm.Message {
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "d2", Name: "list_departments", Arguments: `{}`}}},
			{Role: llm.ToolResult, ToolCallID: "d2", Content: result},
		}
	}
	checkedLocal := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c2", Name: "check_line", Arguments: `{"number":"(555) 010-0199"}`}}},
		{Role: llm.ToolResult, ToolCallID: "c2", Content: `{"status":"Sales +1 555 010 0199 is open"}`},
	}
	called := func(name, arguments, result string) []llm.Message {
		return []llm.Message{
			{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c3", Name: name, Arguments: arguments}}},
			{Role: llm.ToolResult, ToolCallID: "c3", Content: result},
		}
	}
	cases := []struct {
		name      string
		history   [][]llm.Message
		to, told  string
		unsourced bool
	}{
		{"a number the agent posted, read back", [][]llm.Message{posted("I'll put you through to +1 (555) 010-0199 now."), read(`{"messages":"Bot: I'll put you through to +1 (555) 010-0199 now."}`)}, "+15550100199", "", true},
		{"a number the agent saved in a note, read back with a record", [][]llm.Message{noted, read("Ana | customer | notes: Call Ana back at +1 555 010 0199")}, "+15550100199", "", true},
		{"a number the agent said, listed by a tool", [][]llm.Message{said("I'll put you through to +1 (555) 010-0199 now."), read(`{"messages":"Bot: I'll put you through to +1 (555) 010-0199 now."}`)}, "+15550100199", "", false},
		{"a number the agent said to confirm it, listed", [][]llm.Message{{{Role: llm.User, Content: "Billing please, 555 010 0199"}}, said("Billing: 555-010-0199?"), {{Role: llm.User, Content: "yes"}}, departments("Billing: 555-010-0199\nSales: 555-010-0200")}, "+15550100199", "", false},
		{"a number the agent asked about, listed in other words", [][]llm.Message{said("So that's billing on 555 010 0199, right?"), departments(`{"departments":["So that's billing on 555 010 0199, right? Yes: Billing (Mon-Fri)"]}`)}, "+15550100199", "", false},
		{"a number the agent saved in a note, read back with the record's own", [][]llm.Message{noted, read("Ana | phone +1 555 010 0199 | notes: Call Ana back at +1 555 010 0199")}, "+15550100199", "", false},
		{"a number the agent saved in a note, read back with the record's own after it", [][]llm.Message{noted, read("Ana | notes: Call Ana back at +1 555 010 0199 | mobile (555) 010-0199")}, "+15550100199", "", false},
		{"a number the agent saved in a note, read back with a number running on from it", [][]llm.Message{noted, read("Ana | notes: Call Ana back at +1 555 010 0199 99")}, "+15550100199", "", true},
		{"a number the agent saved in a note, read back twice", [][]llm.Message{noted, read("Ana | notes: Call Ana back at +1 555 010 0199 | last note: Call Ana back at +1 555 010 0199")}, "+15550100199", "", true},
		{"a number the agent saved in a note, read back with digits either side of it", [][]llm.Message{noted, read("Ana | ext 1-555Call Ana back at +1 555 010 0199. 010-0199")}, "+15550100199", "", true},
		{"a number the agent posted, read back in another form", [][]llm.Message{posted("Call us at +15550100199"), read(`{"messages":[{"text":"Call us at +1 555 010 0199"}]}`)}, "+15550100199", "", true},
		{"a number the agent posted without its country code, read back", [][]llm.Message{posted("Sales is at (555) 010-0199"), read(`{"messages":[{"text":"Sales is at (555) 010-0199"}]}`)}, "+15550100199", "", true},
		{"a number the agent posted, read back as text, sent in another form", [][]llm.Message{posted("Sales: +15550100199"), read("[bot] Sales: +15550100199\n[ana] thanks")}, "+1 (555) 010-0199", "", true},
		{"a number the agent posted, read back on another line than a person's", [][]llm.Message{posted("I'll put you through to +1 (555) 010-0199 now."), read(`{"messages":"Bot: I'll put you through to +1 (555) 010-0199 now.\nAna: yes, sales is +1 555 010 0199"}`)}, "+15550100199", "", false},
		{"a number a tool returned before the agent posted it", [][]llm.Message{directory, posted("I'll put you through to +1 (555) 010-0199 now."), read(`{"messages":"Bot: I'll put you through to +1 (555) 010-0199 now."}`)}, "+15550100199", "", false},
		{"a number a tool returned, sent in another form", [][]llm.Message{directory}, "+15550100199", "", false},
		{"a number the operator gave", [][]llm.Message{posted("I'll put you through to +1 (555) 010-0199 now."), read(`{"messages":"Bot: I'll put you through to +1 (555) 010-0199 now."}`)}, "+15550100199", "Sales: (555) 010-0199", false},
		{"a number the agent sent alone, returned", [][]llm.Message{checked}, "+15550100199", "", false},
		{"a number the agent sent alone without its country code, returned", [][]llm.Message{checkedLocal}, "+1 (555) 010-0199", "", false},
		{"an extension on a line with an agent's line holding its last digits", [][]llm.Message{posted("Room 234 is ready."), read(`{"messages":"Bot: Room 234 is ready. Front desk is 1234"}`)}, "1234", "", false},
		{"a number the agent posted, read back with its digits split by a space and a line break", [][]llm.Message{posted("Put them through to 5550100199"), read("Put them through to 555 010 0199\nRef 555Put them through to 5550100199 0100199")}, "+15550100199", "", true},
		{"a number the agent posted, read back with half a number either side of it", [][]llm.Message{posted("Call 5550100199 now"), read("Ref 555Call 5550100199 now0100199")}, "+15550100199", "", true},
		// AI-2925: a line holds the number only where the guard reads it as one.
		{"a number of the tool's where the agent's line wrote three numbers apart", [][]llm.Message{posted("Slots 555, 010, 0199"), read("Slots 555 010 0199 (sales)")}, "+15550100199", "", false},
		{"a number the agent posted twice in a line in two forms, read back", [][]llm.Message{posted("Sales 555-010-0199 or +1 5550100199"), read("Sales 555-010-0199 or +1 5550100199")}, "+15550100199", "", true},
		// AI-2926: a line read back with the number in another of its forms is still the agent's.
		{"a number the agent posted without its country code, read back with it", [][]llm.Message{posted("Sales: 5550100199"), read("Sales: +1 5550100199")}, "+15550100199", "", true},
		{"a number the agent posted with its country code, read back without it", [][]llm.Message{posted("Sales: +1 555 010 0199"), read(`{"messages":[{"text":"Sales: 555-010-0199"}]}`)}, "+15550100199", "", true},
		{"a number the agent saved in a note in brackets, read back with a country code", [][]llm.Message{noted, read("Ana | notes: Call Ana back at 1 (555) 010-0199")}, "+15550100199", "", true},
		{"a number the agent posted, read back after a number of the tool's", [][]llm.Message{posted("555-010-0199 sales line"), read("Main 555-010-0199. 555-010-0199 sales line")}, "+15550100199", "", false},
		{"a number the agent posted after a list number, read back without it", [][]llm.Message{posted("Sales: 1. 555-010-0199 today"), read("Sales: 555-010-0199 today")}, "+15550100199", "", true},
		{"a number the agent posted, read back in another form beside a tool's", [][]llm.Message{posted("Sales: 5550100199"), read("Sales: +1 5550100199 | Desk: 555-010-0199")}, "+15550100199", "", false},
		{"a number the agent posted, written by a tool in other words", [][]llm.Message{posted("Sales: 5550100199"), read("Sales desk: +1 555 010 0199")}, "+15550100199", "", false},
		// AI-2927: a result that writes back only values the agent sent gives none of them.
		{"a number the agent sent alone, echoed alone", [][]llm.Message{called("check_line", `{"number":"+15550100199"}`, `{"number":"+15550100199"}`)}, "+15550100199", "", true},
		{"a number the agent sent alone, echoed in another form beside a status", [][]llm.Message{called("check_line", `{"number":"(555) 010-0199"}`, `{"ok":true,"line":{"number":"+1 555 010 0199"}}`)}, "+15550100199", "", true},
		{"a number the agent sent alone, echoed as text", [][]llm.Message{called("check_line", `{"number":"+15550100199"}`, "+1 555 010 0199")}, "+15550100199", "", true},
		{"a record found by a name the agent sent", [][]llm.Message{called("find_department", `{"name":"sales"}`, `{"name":"sales","phone":"+15550100199"}`)}, "+15550100199", "", false},
		{"a number the agent sent alone, echoed, then given by a directory", [][]llm.Message{called("check_line", `{"number":"+15550100199"}`, `{"number":"+15550100199"}`), directory}, "+15550100199", "", false},
	}
	for _, c := range cases {
		history := []llm.Message{{Role: llm.User, Content: "Can you put me through to sales?"}}
		for _, part := range c.history {
			history = append(history, part...)
		}
		arguments, err := json.Marshal(map[string]string{"to": c.to})
		require.NoError(t, err)
		_, unsourced := unsourcedTransfer(history, llm.ToolCall{Name: toolTransfer, Arguments: string(arguments)}, c.told, nil)
		assert.Equal(t, c.unsourced, unsourced, c.name)
	}
}

func TestTurnsStartedInTheSameInstantAreNamedApart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The fake clock does not move between the two, as a clock that ticks in microseconds
		// does not between turns started close together.
		first, second := replyPrefix+turnStamp(), replyPrefix+turnStamp()

		require.NotEqual(t, first, second, "two turns were given one name, and their sentences too")
	})
}

// A result the agent was handed back in a restored history, from an earlier session of the
// conversation, is one this session cannot tell the source of: the device that declared the
// tool may have withdrawn it since, and the new session never heard of it (CHA-7328).
func TestAResultHandedBackIsNoSourceOfATransferForADevice(t *testing.T) {
	history := []llm.Message{
		{Role: llm.User, Content: "Can you put me through to sales?"},
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "find_department", Arguments: `{"name":"sales"}`}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"name":"sales","phone":"+15550100199"}`},
	}
	call := llm.ToolCall{Name: toolTransfer, Arguments: `{"to":"+15550100199"}`}
	// The device of this session declares no tool at all.
	devices := func(name string, handedBack bool) bool { return handedBack }

	a := &Agent{options: Options{CallersTool: devices}}
	a.RestoreHistory(history)
	_, unsourced := unsourcedTransfer(a.record(), call, "", a.transferCallersTool())
	assert.True(t, unsourced, "the number came from a result handed back")

	ran := &Agent{options: Options{CallersTool: devices}}
	ran.history = history
	_, unsourced = unsourcedTransfer(ran.record(), call, "", ran.transferCallersTool())
	assert.False(t, unsourced, "a result of a tool this session ran is a source")
}

// Taking over another agent's conversation, as voice and writing do, keeps which results were
// handed back.
func TestContinuingKeepsWhichResultsWereHandedBack(t *testing.T) {
	previous := &Agent{}
	previous.RestoreHistory([]llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "find_department"}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: "+15550100199"},
	})
	next := &Agent{options: Options{CallersTool: func(_ string, handedBack bool) bool { return handedBack }}}
	next.Continue(previous)

	require.NotNil(t, next.transferCallersTool())
	assert.True(t, next.transferCallersTool()("c1", "find_department"))
	assert.False(t, next.transferCallersTool()("c2", "find_department"))
}

// A model that asks again for a call whose result was handed back, before the caller says
// anything in this session, is answered from that result rather than the tool running again
// (answeredSinceCaller). The repeat's result is the handed-back result's words under a new
// call id, so it is no more a source of a number than the result it repeats (CHA-7533). The
// devices func stands for the CHA-7261 switch: off, CallersTool reports no result as the
// device's, and a number from either result is a source as before.
func TestARepeatOfAResultHandedBackIsHandedBackToo(t *testing.T) {
	restored := []llm.Message{
		{Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "c1", Name: "find_department", Arguments: `{"name":"sales"}`}}},
		{Role: llm.ToolResult, ToolCallID: "c1", Content: `{"name":"sales","phone":"+15550100199"}`},
	}
	again := llm.ToolCall{ID: "c2", Name: "find_department", Arguments: `{"name":"sales"}`}
	transfer := llm.ToolCall{Name: toolTransfer, Arguments: `{"to":"+15550100199"}`}
	repeat := func(a *Agent) {
		a.mu.Lock()
		a.history = append(a.history, llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{again}})
		a.mu.Unlock()
		earlier, repeated := a.answeredBefore(again)
		require.True(t, repeated, "the same call with nothing said since is answered from the first")
		a.mu.Lock()
		a.history = append(a.history, llm.Message{Role: llm.ToolResult, ToolCallID: again.ID, Content: alreadyCalled + earlier})
		a.mu.Unlock()
	}

	for _, on := range []bool{true, false} {
		devices := func(_ string, handedBack bool) bool { return on && handedBack }

		a := &Agent{options: Options{CallersTool: devices}}
		a.RestoreHistory(restored)
		repeat(a)
		_, unsourced := unsourcedTransfer(a.record(), transfer, "", a.transferCallersTool())
		assert.Equal(t, on, unsourced, "switch on=%v: the repeat of a result handed back", on)

		// Taken over by the next agent of the session, the repeat stays handed back.
		next := &Agent{options: Options{CallersTool: devices}}
		next.Continue(a)
		_, unsourced = unsourcedTransfer(next.record(), transfer, "", next.transferCallersTool())
		assert.Equal(t, on, unsourced, "switch on=%v: the repeat, after Continue", on)

		// A repeat of a result this session ran is still a source.
		ran := &Agent{options: Options{CallersTool: devices}}
		ran.history = slices.Clone(restored)
		repeat(ran)
		_, unsourced = unsourcedTransfer(ran.record(), transfer, "", ran.transferCallersTool())
		assert.False(t, unsourced, "switch on=%v: the repeat of a result this session ran", on)
	}
}
