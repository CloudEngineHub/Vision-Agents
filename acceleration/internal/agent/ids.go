package agent

import (
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/GetStream/Vision-Agents/acceleration/internal/harness"
	"github.com/GetStream/Vision-Agents/acceleration/internal/llm"
)

// placeholderName reports a name argument filled with a stand-in for one the caller never
// gave, such as "Caller" or "John Doe", or with words of a note the router wrote into the
// conversation itself (fromNote), which is nobody's name.
func placeholderName(history []llm.Message, call llm.ToolCall) (string, bool) {
	var arguments map[string]any
	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return "", false
	}
	for key, value := range arguments {
		text, ok := value.(string)
		if !ok || (key != "name" && !strings.HasSuffix(key, "_name")) {
			continue
		}
		if (slices.Contains(placeholders, strings.ToLower(strings.TrimSpace(text))) || fromNote(text)) &&
			!nameWasGiven(history, text) {
			return text, true
		}
	}
	return "", false
}

// formatVerb is a fmt verb, where a note written as a format string has words of its own.
var formatVerb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)

// noteSentence ends a sentence of a note.
var noteSentence = regexp.MustCompile(`[.?!;:]`)

// fromNote reports whether text was taken from a note the router writes into the
// conversation itself, the harness's (harness.Notes) and the agent's own (composeNote,
// approvalSilence, approvalSpokenOver): it is three or more words lying wholly inside one of them, or it holds one
// of their sentences whole. A name that only shares a few words with a note, "On With The
// Show" with "Carry on with the caller", is not taken from it.
func fromNote(text string) bool {
	words := func(text string) string {
		return " " + strings.Join(strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}), " ") + " "
	}
	said := words(text)
	for _, note := range append(harness.Notes(), composeNote, approvalSilence, approvalSpokenOver) {
		for _, part := range formatVerb.Split(note, -1) {
			if len(strings.Fields(said)) >= 3 && strings.Contains(words(part), said) {
				return true
			}
			for _, sentence := range noteSentence.Split(part, -1) {
				if sentence := words(sentence); len(strings.Fields(sentence)) >= 3 && strings.Contains(said, sentence) {
					return true
				}
			}
		}
	}
	return false
}

// A name field can identify a place or business, not just a person. The lexical
// heuristics must not reject a name the caller or a successful tool already gave. A tool that
// reads back what the agent wrote with the name in it does not give it (heldLines.cut).
func nameWasGiven(history []llm.Message, name string) bool {
	words := func(text string) string {
		return " " + strings.ToLower(strings.Join(strings.FieldsFunc(text, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r)
		}), " ")) + " "
	}
	wanted := words(name)
	if wanted == "  " {
		return false
	}
	// results are the successful tool results, each with how many lines the agent had written by then.
	type result struct {
		content string
		wrote   int
	}
	var results []result
	var wrote ownLines
	for _, message := range history {
		switch message.Role {
		case llm.User:
			if strings.Contains(words(message.Content), wanted) {
				return true
			}
		case llm.Assistant:
			wrote.write(message)
		case llm.ToolResult:
			if !failedResult(message.Content) {
				results = append(results, result{message.Content, len(wrote)})
			}
		}
	}
	// A value gives the name whole, wherever its words break, but for the lines in it that read back
	// what the agent wrote. A line of the agent's holds the name only where it wrote it as words:
	// its letters run together across other words, or inside them, are no name.
	named := slices.Clone(wrote)
	for i, line := range named {
		if !strings.Contains(words(line.text), wanted) {
			named[i] = writtenLine{}
		}
	}
	held := named.holding(alphanumeric(name))
	for _, given := range results {
		var contains func(any) bool
		contains = func(value any) bool {
			switch value := value.(type) {
			case string:
				if !strings.Contains(words(value), wanted) {
					return false
				}
				rest := held.cut(value, given.wrote, nil)
				return strings.Contains(words(rest), wanted)
			case []any:
				return slices.ContainsFunc(value, contains)
			case map[string]any:
				for _, child := range value {
					if contains(child) {
						return true
					}
				}
			}
			return false
		}
		var value any
		if json.Unmarshal([]byte(given.content), &value) != nil {
			value = given.content
		}
		if contains(value) {
			return true
		}
	}
	return false
}

// ownLines are the lines the agent wrote, in its replies and in the arguments of its calls (asWritten).
// A tool that reads back a channel, a thread or a message returns them too, and what the agent wrote is
// no source of an ID, a number or a name in it.
type ownLines []writtenLine

// writtenLine is a line the agent wrote, as it wrote it and alphanumeric.
type writtenLine struct {
	text, letters string
}

// write adds the lines of what an assistant message says and of the arguments of each call it makes.
func (own *ownLines) write(message llm.Message) {
	own.add(message.Content)
	own.send(message)
}

// send adds the lines of the arguments of each call an assistant message makes: a note it saved or a
// message it sent, which a tool may read back. A number guard counts only these: an agent reads a
// number back to the caller to confirm it ("Billing: 555-010-0199?"), and a tool may well list it.
func (own *ownLines) send(message llm.Message) {
	for _, made := range message.ToolCalls {
		own.add(asWritten(made.Arguments))
	}
}

// add adds the lines of text.
func (own *ownLines) add(text string) {
	for _, line := range strings.Split(text, "\n") {
		*own = append(*own, writtenLine{line, alphanumeric(line)})
	}
}

// heldLines are the lines the agent wrote with a value in them (ownLines.holding), in the order it
// wrote them.
type heldLines []heldLine

// heldLine is a line the agent wrote, with how many lines it had written before it.
type heldLine struct {
	line string
	at   int
}

// holding returns the lines with one of wanted in them, each of wanted alphanumeric, the forms of one
// value. A line that is the value alone, an argument's, is not one: every line that gives the value
// holds it.
func (own ownLines) holding(wanted ...string) heldLines {
	var held heldLines
	for at, line := range own {
		if !slices.Contains(wanted, line.letters) && slices.ContainsFunc(wanted, func(value string) bool { return strings.Contains(line.letters, value) }) {
			held = append(held, heldLine{line.letters, at})
		}
	}
	return held
}

// numberAt is where a number guard finds the number it checks in a text, from byte start to end, with the
// digits it reads it as.
type numberAt struct {
	start, end int
	digits     string
}

// holdingNumber returns the lines that hold a number where numbers, the guard's own reading of a text, finds
// it, each spelled with the number in it as one word. "Booked at 10:56, 30 min" holds no 5630: its digits
// only run together once its separators are dropped. Only a line with one of wanted in it, the number's
// forms, is read. A line that is the number alone, an argument's, is not one: every line that gives the
// number holds it.
func (own ownLines) holdingNumber(numbers func(string) []numberAt, wanted ...string) heldLines {
	var held heldLines
	for at, line := range own {
		if !slices.ContainsFunc(wanted, func(value string) bool { return strings.Contains(line.letters, value) }) {
			continue
		}
		found := numbers(line.text)
		if len(found) == 0 {
			continue
		}
		if written, _, _ := spelled(line.text, found); written != numberWord(found[0].digits) {
			held = append(held, heldLine{written, at})
		}
	}
	return held
}

// echoes reports whether content, a tool's result, writes back only the arguments of the call it answers
// (asked): it has a string or a number, and each one that is not empty is a line of them, read as numbers
// reads the number, in any of its forms. true, false and null are no data. A lookup that answers
// {"last4":"5630"} to last4=5630 gives no number; a record that writes it beside data of its own,
// {"member":"Ana Lind","last4":"5630"}, does. Only the call it answers is read: a record a later call
// finds may well hold a number the agent sent before.
func (asked ownLines) echoes(content string, numbers func(string) []numberAt) bool {
	var value any
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	if !json.Valid([]byte(content)) || decoder.Decode(&value) != nil {
		value = content
	}
	echoed := false
	var walk func(any) bool
	walk = func(value any) bool {
		switch typed := value.(type) {
		case string:
			written, _, _ := spelled(typed, numbers(typed))
			echoed = true
			return written == "" || slices.ContainsFunc(asked, func(line writtenLine) bool {
				sent, _, _ := spelled(line.text, numbers(line.text))
				return sent == written
			})
		case json.Number:
			return walk(typed.String())
		case []any:
			return !slices.ContainsFunc(typed, func(inner any) bool { return !walk(inner) })
		case map[string]any:
			for _, inner := range typed {
				if !walk(inner) {
					return false
				}
			}
		}
		return true
	}
	return walk(value) && echoed
}

// before returns the lines the agent had written once it had written upto lines.
func (held heldLines) before(upto int) heldLines {
	end, _ := slices.BinarySearchFunc(held, upto, func(line heldLine, upto int) int { return line.at - upto })
	return held[:end]
}

// cut returns text, a tool's, without the lines held by the time the agent had written upto lines
// that it reads back, each cut where it stands: what is left is what the tool wrote beside
// them. A record that holds a note the agent saved, "Ana | phone +1 555 010 0199 | notes: Call Ana
// back at +1 555 010 0199", still gives the phone. numbers, nil for none, finds the number the lines
// were spelled with (holdingNumber), so that a line read back with the number in another form, "+1
// 5550100199" for "5550100199", is cut too.
func (held heldLines) cut(text string, upto int, numbers func(string) []numberAt) string {
	held = held.before(upto)
	if len(held) == 0 {
		return text
	}
	text = html.UnescapeString(text)
	var found []numberAt
	if numbers != nil {
		found = numbers(text)
	}
	written, from, to := spelled(text, found)
	gone := make([]bool, len(text))
	for _, own := range held {
		for start := 0; ; {
			found := strings.Index(written[start:], own.line)
			if found < 0 {
				break
			}
			found += start
			for at := from[found]; at < to[found+len(own.line)-1]; at++ {
				gone[at] = true
			}
			start = found + len(own.line)
		}
	}
	// Each cut is a line break, so that nothing the tool wrote either side of it runs together.
	var kept strings.Builder
	for at := range len(text) {
		if !gone[at] {
			kept.WriteByte(text[at])
		} else if at == 0 || !gone[at-1] {
			kept.WriteByte('\n')
		}
	}
	return kept.String()
}

// numberWord is how spelled writes a number: its digits between two marks no alphanumeric text holds.
func numberWord(digits string) string {
	return "#" + digits + "#"
}

// spelled returns text alphanumeric, as alphanumeric writes it, but for each of numbers in it, which is
// written as one word (numberWord), with the span of text each byte of it stands for. numbers are in the
// order they stand in text; those that overlap are one.
func spelled(text string, numbers []numberAt) (written string, from, to []int) {
	var letters strings.Builder
	next := 0
	for at := 0; at < len(text); {
		if next < len(numbers) && numbers[next].start <= at {
			number := numbers[next]
			for next++; next < len(numbers) && numbers[next].start < number.end; next++ {
				number.end = max(number.end, numbers[next].end)
			}
			word := numberWord(number.digits)
			for range len(word) {
				from, to = append(from, number.start), append(to, number.end)
			}
			letters.WriteString(word)
			at = number.end
			continue
		}
		r, size := utf8.DecodeRuneInString(text[at:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			lower := string(unicode.ToLower(r))
			for range len(lower) {
				from, to = append(from, at), append(to, at+size)
			}
			letters.WriteString(lower)
		}
		at += size
	}
	return letters.String(), from, to
}

// toolResult is a successful tool result, with how many lines the agent had sent by then (ownLines).
type toolResult struct {
	content string
	wrote   int
	asked   ownLines
}

// calledWith returns the lines of the arguments of each call an assistant message makes, by the call's ID.
func calledWith(message llm.Message) map[string]ownLines {
	asked := map[string]ownLines{}
	for _, made := range message.ToolCalls {
		var own ownLines
		own.add(asWritten(made.Arguments))
		asked[made.ID] = own
	}
	return asked
}

// toolResults returns the lines the agent sent in the arguments of its calls in history (ownLines.send)
// and its successful tool results, each with the lines of the arguments of the call it answers.
func toolResults(history []llm.Message) (sent ownLines, results []toolResult) {
	asked := map[string]ownLines{}
	for _, message := range history {
		switch message.Role {
		case llm.Assistant:
			sent.send(message)
			maps.Copy(asked, calledWith(message))
		case llm.ToolResult:
			// A refusal quotes the value refused: "56305" refused let 5630 through.
			if !failedResult(message.Content) {
				results = append(results, toolResult{message.Content, len(sent), asked[message.ToolCallID]})
			}
		}
	}
	return sent, results
}

// unheardNumber reports an argument of four or more digits that neither the caller, a tool
// nor the operator's instructions (told) ever gave, and that is a near miss of a number the
// caller said (nearMiss): digits reordered from what the caller said ("six three zero five"
// sent as 5630), or a phone number with a digit dropped. A number that is no near miss is the
// model's to work out, such as a year from "next year", and is let through.
func unheardNumber(history []llm.Message, call llm.ToolCall, told string) (key, value string, heard []string, unheard bool) {
	var arguments map[string]any
	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return "", "", nil, false
	}
	sources := []string{told}
	// spoken are the numbers the caller said, each as its digits alone.
	var spoken []string
	for _, message := range history {
		switch message.Role {
		case llm.User:
			sources = append(sources, message.Content, withSpokenSeparators(digitsFor(message.Content)))
			for _, number := range digitRun.FindAllString(digitsFor(message.Content), -1) {
				if len(number) >= 3 && !slices.Contains(heard, number) {
					heard = append(heard, number)
				}
			}
			spoken = append(spoken, digitGroups(message.Content, withSpokenSeparators(digitsFor(message.Content)))...)
		}
	}
	spoken = append(spoken, heard...)
	digits := digitGroups(sources...)
	sent, results := toolResults(history)
	// groups are the numbers each result writes, as its digits alone. lines are its lines (asWritten),
	// read only for a result with the number in it once the agent sent it: a long call holds many.
	groups := make([][]string, len(results))
	for i, result := range results {
		groups[i] = digitGroups(result.content)
	}
	lines := make([][]string, len(results))
	keys := make([]string, 0, len(arguments))
	for name := range arguments {
		keys = append(keys, name)
	}
	slices.Sort(keys)
	for _, name := range keys {
		text, ok := arguments[name].(string)
		if !ok || len(text) < 4 || !allDigits(text) {
			continue
		}
		given := func(digits []string) bool {
			return slices.ContainsFunc(digits, func(said string) bool { return strings.Contains(said, text) })
		}
		if given(digits) {
			continue
		}
		// numbers finds each number written (numberGroup) that holds text, as given reads a source.
		numbers := func(source string) []numberAt {
			var found []numberAt
			for _, span := range numberGroup.FindAllStringIndex(source, -1) {
				if group := digitGroups(source[span[0]:span[1]]); given(group) {
					found = append(found, numberAt{span[0], span[1], group[0]})
				}
			}
			return found
		}
		held := sent.holdingNumber(numbers, text)
		returns := false
		for i, result := range results {
			if !given(groups[i]) || result.asked.echoes(result.content, numbers) {
				continue
			}
			if len(held.before(result.wrote)) == 0 {
				returns = true
				break
			}
			if lines[i] == nil {
				lines[i] = strings.Split(asWritten(result.content), "\n")
			}
			if slices.ContainsFunc(lines[i], func(line string) bool {
				rest := held.cut(line, result.wrote, numbers)
				return given(digitGroups(rest))
			}) {
				returns = true
				break
			}
		}
		if returns {
			continue
		}
		if slices.ContainsFunc(spoken, func(said string) bool { return nearMiss(text, said) }) {
			return name, text, heard, true
		}
	}
	return "", "", nil, false
}

// unsourcedTransfer reports the number of a transfer that neither the operator's instructions
// (told) nor a successful tool gave. Unlike unheardNumber it does not count the caller as a
// source: anyone can read out a number and be put through to it. Nor, for the same reason, is
// a tool callers reports as the caller's own (Options.CallersTool): its result is whatever the
// caller's device says.
func unsourcedTransfer(history []llm.Message, call llm.ToolCall, told string, callers func(id, name string) bool) (to string, unsourced bool) {
	var arguments transferArguments
	if call.Name != toolTransfer || json.Unmarshal([]byte(call.Arguments), &arguments) != nil || strings.TrimSpace(arguments.To) == "" {
		return "", false
	}
	wanted := strings.Join(digitGroups(arguments.To), "")
	// The agent may have written the number without its country code, as a US number is written.
	forms := []string{wanted}
	if local, ok := strings.CutPrefix(wanted, "1"); ok && len(local) == 10 {
		forms = append(forms, local)
	}
	// written finds where source writes the number as its digits alone.
	written := func(source string) []numberAt {
		var found []numberAt
		for _, at := range writtenNumber.FindAllStringIndex(source, -1) {
			run := source[at[0]:at[1]]
			groups := digitGroups(run)
			spans := numberGroup.FindAllStringIndex(run, -1)
			// Digits run on from a number unless a mark sets them off: before it only a closing
			// bracket or a full stop ("1. 555", "+44 (555)" is not one), after it also an opening
			// bracket, as in "1111 (9am" or "1111. 24/7".
			before := func(i int) bool {
				if i == 0 {
					return true
				}
				gap := strings.TrimSpace(run[spans[i-1][1]:spans[i][0]])
				return gap != "" && strings.Trim(gap, ").") == ""
			}
			after := func(i int) bool {
				return i == len(groups) || strings.ContainsAny(run[spans[i-1][1]:spans[i][0]], "().")
			}
			// Digits beside the number, "(9am-5pm)" or "24/7", are not part of it.
			for start := range groups {
				for end := start + 1; end <= len(groups); end++ {
					digits := strings.Join(groups[start:end], "")
					// A US number written without its country code is the same line, unless
					// digits run on from it unmarked, as a country code or a second number do.
					if (digits == wanted || len(digits) == 10 && "1"+digits == wanted) && before(start) && after(end) {
						found = append(found, numberAt{at[0] + spans[start][0], at[0] + spans[end-1][1], wanted})
					}
				}
			}
		}
		return found
	}
	// gives reports whether source writes the number as its digits alone.
	gives := func(source string) bool { return len(written(source)) > 0 }
	if gives(told) {
		return "", false
	}
	// held are the lines the agent sent with the number in them (ownLines.send, holdingNumber), and sent how
	// many it sent: read as the call goes, a source early in a long call is found without reading the rest.
	// asked are the lines of the arguments of each call, by its ID.
	var held heldLines
	sent := 0
	asked := map[string]ownLines{}
	names := map[string]string{}
	for _, message := range history {
		switch message.Role {
		case llm.Assistant:
			var own ownLines
			own.send(message)
			for _, line := range own.holdingNumber(written, forms...) {
				held = append(held, heldLine{line.line, sent + line.at})
			}
			sent += len(own)
			maps.Copy(asked, calledWith(message))
			for _, made := range message.ToolCalls {
				names[made.ID] = made.Name
			}
		case llm.ToolResult:
			// A refusal quotes the value refused: "56305" refused let 5630 through.
			if failedResult(message.Content) || !gives(message.Content) || asked[message.ToolCallID].echoes(message.Content, written) {
				continue
			}
			if len(held) == 0 || slices.ContainsFunc(strings.Split(asWritten(message.Content), "\n"), func(line string) bool {
				rest := held.cut(line, sent, written)
				return gives(rest)
			}) {
				// Asked last, of a result that would give the number, so a caller counting
				// what it changes counts only that.
				if callers != nil && callers(message.ToolCallID, names[message.ToolCallID]) {
					continue
				}
				return "", false
			}
		}
	}
	return arguments.To, true
}

// unsourcedTransferResult is what a transfer to a number only the caller gave is answered with.
func unsourcedTransferResult(to string) string {
	return fmt.Sprintf(didNotWork+"%q was not given by the operator or a tool, so it is not a number "+
		"to transfer to. Do not transfer. Tell the caller you cannot put them through to that number.", to)
}

// sipTransferResult is the tool result for a transfer whose to is a SIP address that the model wrote.
const sipTransferResult = didNotWork + "a SIP address is not a number you may transfer to. The operator can " +
	"add it as a named SIP destination. Do not transfer. Tell the caller you cannot put them through to that address."

// outsideTransferResult is what a transfer is answered with when the agent reads outside text
// and the number is not in the operator's instructions.
func outsideTransferResult(to string) string {
	return fmt.Sprintf(didNotWork+"%q is not a number you may transfer to. A number from a search, "+
		"a knowledge page or a tool result is not enough: transfer only to a number in your instructions. "+
		"The operator can add this one as a named destination. Do not transfer. Tell the caller you "+
		"cannot put them through to that number.", to)
}

// digitGroups returns every number written in texts (numberGroup) as its digits alone.
func digitGroups(texts ...string) []string {
	var digits []string
	for _, text := range texts {
		for _, group := range numberGroup.FindAllString(text, -1) {
			digits = append(digits, strings.Map(func(r rune) rune {
				if unicode.IsDigit(r) {
					return r
				}
				return -1
			}, group))
		}
	}
	return digits
}

// nearMiss reports whether value is a number the caller said, written wrongly in the way a
// number is misheard or miscopied: the same digits in another order, or one digit dropped. A
// single digit changed is not counted: it is also what a number worked out from one said
// looks like, such as next year's from this year's.
//
// Numbers said one after another can run together in the transcript ("six three zero five,
// fourteen" is written 630514), so the number may also be the start or the end of what the
// caller said.
func nearMiss(value, said string) bool {
	for _, length := range []int{len(value), len(value) + 1} {
		if length > len(said) {
			continue
		}
		for _, part := range []string{said[:length], said[len(said)-length:]} {
			if part == value {
				continue
			}
			if length == len(value) {
				a, b := []byte(value), []byte(part)
				slices.Sort(a)
				slices.Sort(b)
				if string(a) == string(b) {
					return true
				}
				continue
			}
			for at := range part {
				if part[:at]+part[at+1:] == value {
					return true
				}
			}
		}
	}
	return false
}

var digitRun = regexp.MustCompile(`\d+`)

// numberGroup is one number as written, its dashes and brackets included: "512-555-0178".
// Numbers apart are kept apart, so "2745, last four 6305" holds no 5630.
var numberGroup = regexp.MustCompile(`\d(?:[\d().-]*\d)?`)

// writtenNumber is a number as people write it, its spaces, dots, dashes and brackets
// included: "+1 (555) 000-1111". A line break ends it, and so do more than two separators in a row.
var writtenNumber = regexp.MustCompile(`\d(?:[ ().-]{0,2}\d)*`)

func allDigits(text string) bool {
	return strings.IndexFunc(text, func(r rune) bool { return !unicode.IsDigit(r) }) < 0
}

// unheardResult is what a call with a number nobody gave is answered with.
func unheardResult(key, value string, heard []string) string {
	result := fmt.Sprintf(didNotWork+"the caller never said %q, and no tool returned it, so it cannot be "+
		"the %s. ", value, key)
	if len(heard) > 0 {
		result += "The numbers the caller said are: " + strings.Join(heard, ", ") + ". "
	}
	return result + "Call again with the one they gave, digit for digit, or read back what you heard and ask."
}

// misspelledName reports a name argument holding the word the transcriber wrote beside a
// spelling the caller gave, where that word is not what they spelled. Suppose a caller says
// "The name is Odenor, o d e n o r" and the transcriber writes "The name is Aldenor, o d e n
// o r": the letters are what the caller said, and Aldenor is the transcriber's guess at the
// name.
//
// Only that word is refused, and only when it is close to the spelling (closeTo): another
// name the caller gives, however like the spelled one, is theirs. A name the caller spelled
// exactly at some point in the call is let through even where it is also the word beside
// another spelling: the transcriber hears the same letters differently from one spelling to
// the next ("n o a h", then "n o a a").
func misspelledName(history []llm.Message, call llm.ToolCall) (name, spelled string, misspelled bool) {
	var arguments map[string]any
	if json.Unmarshal([]byte(call.Arguments), &arguments) != nil {
		return "", "", false
	}
	var spellings []string
	// misheard maps the word written beside a spelling to the spelling.
	misheard := map[string]string{}
	for _, message := range history {
		if message.Role != llm.User {
			continue
		}
		spellings = append(spellings, spelledNames(message.Content)...)
		for word, spelling := range writtenBeside(message.Content) {
			misheard[word] = spelling
		}
	}
	if len(misheard) == 0 {
		return "", "", false
	}
	keys := make([]string, 0, len(arguments))
	for key := range arguments {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		text, ok := arguments[key].(string)
		if !ok || (key != "name" && !strings.HasSuffix(key, "_name")) {
			continue
		}
		for _, word := range strings.Fields(text) {
			word = alphanumeric(word)
			if spelling, beside := misheard[word]; beside && !slices.Contains(spellings, word) {
				return text, spelling, true
			}
		}
	}
	return "", "", false
}

// writtenBeside maps the word written right before or right after each spelling in a message
// to the spelling, where that word is close to it (closeTo) and not the same.
func writtenBeside(text string) map[string]string {
	runes := []rune(strings.ToLower(text))
	isLetter := func(at int) bool { return at >= 0 && at < len(runes) && unicode.IsLetter(runes[at]) }
	// before is the word that ends at or before at, and after the word that starts at or after it.
	before := func(at int) string {
		for at >= 0 && !isLetter(at) {
			at--
		}
		end := at + 1
		for isLetter(at) {
			at--
		}
		return string(runes[at+1 : end])
	}
	after := func(at int) string {
		for at < len(runes) && !isLetter(at) {
			at++
		}
		start := at
		for isLetter(at) {
			at++
		}
		return string(runes[start:at])
	}
	beside := map[string]string{}
	for _, run := range spelledRuns(runes) {
		for _, word := range []string{before(run.start - 1), after(run.end)} {
			if len(word) >= 3 && word != run.letters && closeTo(word, run.letters) {
				beside[word] = run.letters
			}
		}
	}
	return beside
}

// spelledNames are the names a caller spelled out in one message, lowercase: three or more
// single letters read out one at a time, "o d e n o r", "K-O-V-A-C", "J. O. H. N.".
//
// A spelling's letters are joined by one kind of separator, spaces, commas, hyphens or
// periods, and a change of separator ends it: in "k l e i n. I need" the period ends the
// sentence, and read as one more letter the "I" made Klein "kleini". A letter only
// counts when it stands alone: in "that's a l m e i d a" the s ends a word, and read as a
// spelled letter it made Almeida "Salmeida".
//
// A caller saying a name and then spelling it with the next one in a single breath ("Kay
// Jensen. That's k a i j e n s e n") gives the transcriber no pause to write. A spelling
// that opens or closes with a name said in the same message is also read as the two
// names, so Kai and Jensen are each spelled as well as kaijensen.
func spelledNames(text string) []string {
	runes := []rune(strings.ToLower(text))
	var runs []string
	for _, run := range spelledRuns(runes) {
		runs = append(runs, run.letters)
	}
	if len(runs) == 0 {
		return nil
	}
	said := strings.FieldsFunc(string(runes), func(r rune) bool { return !unicode.IsLetter(r) })
	spellings := slices.Clone(runs)
	for _, run := range runs {
		for _, word := range said {
			if len(word) < 3 || len(run)-len(word) < 2 {
				continue
			}
			if rest, opens := strings.CutPrefix(run, word); opens {
				spellings = append(spellings, word, rest)
			}
			if rest, closes := strings.CutSuffix(run, word); closes {
				spellings = append(spellings, rest, word)
			}
		}
	}
	return spellings
}

// spelledRun is one spelling in a message: its letters, and where in the message's runes it
// starts and ends.
type spelledRun struct {
	letters    string
	start, end int
}

// spelledRuns finds the spellings in a lowercased message, as spelledNames describes them.
func spelledRuns(runes []rune) []spelledRun {
	alone := func(at int) bool {
		return at < len(runes) && unicode.IsLetter(runes[at]) &&
			(at == 0 || !unicode.IsLetter(runes[at-1]) && runes[at-1] != '\'' && runes[at-1] != '’') &&
			(at+1 == len(runes) || !unicode.IsLetter(runes[at+1]))
	}
	var runs []spelledRun
	for at := 0; at < len(runes); at++ {
		if !alone(at) {
			continue
		}
		start := at
		letters := []rune{runes[at]}
		kind := rune(0)
		for {
			next := at + 1
			for next < len(runes) && strings.ContainsRune(" \t\n,.-", runes[next]) {
				next++
			}
			if next == at+1 || !alone(next) {
				break
			}
			separator := separatorKind(runes[at+1 : next])
			if kind == 0 {
				kind = separator
			} else if separator != kind {
				break
			}
			letters = append(letters, runes[next])
			at = next
		}
		if len(letters) >= 3 {
			runs = append(runs, spelledRun{string(letters), start, at + 1})
		}
	}
	return runs
}

// separatorKind names what joins two spelled letters: a comma, a period or a hyphen when
// there is one, and a space when there is only space.
func separatorKind(between []rune) rune {
	for _, kind := range []rune{',', '.', '-'} {
		if slices.Contains(between, kind) {
			return kind
		}
	}
	return ' '
}

// closeTo reports whether two words are near enough to be one name heard two ways: the same
// first or last two letters, and lengths within three.
func closeTo(a, b string) bool {
	if d := len(a) - len(b); d > 3 || d < -3 || len(a) < 2 || len(b) < 2 {
		return false
	}
	return a[len(a)-2:] == b[len(b)-2:] || a[:2] == b[:2]
}

// misspelledResult is what a call with a misspelled name is answered with.
func misspelledResult(name, spelled string) string {
	return fmt.Sprintf(didNotWork+"the caller spelled the name out as %s, so it is %s, not %q. Call "+
		"again with it.", strings.Join(strings.Split(spelled, ""), " "),
		strings.ToUpper(spelled[:1])+spelled[1:], name)
}

var placeholders = []string{"caller", "the caller", "customer", "guest", "user", "john doe", "jane doe", "unknown", "n/a"}

// placeholderResult is what a call with a stand-in name is answered with.
func placeholderResult(name string) string {
	return fmt.Sprintf(didNotWork+"%q is not a name the caller gave. Call again with the name they "+
		"gave, or ask them for it.", name)
}

// asWritten is text with the escapes of JSON undone: the keys and values of a JSON value, one
// per line, each number as it was written. Text that is not JSON is returned as it is.
func asWritten(text string) string {
	var written []string
	writtenFields(text, func(_ []string, value string) { written = append(written, value) })
	return strings.Join(written, "\n")
}

// writtenFields calls visit with each key and value of a JSON text, as asWritten writes them,
// and the keys it stands under. Text that is not JSON is one value under no key.
func writtenFields(text string, visit func(under []string, value string)) {
	var value any
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	if !json.Valid([]byte(text)) || decoder.Decode(&value) != nil {
		visit(nil, text)
		return
	}
	var walk func([]string, any)
	walk = func(under []string, value any) {
		switch typed := value.(type) {
		case string:
			visit(under, typed)
		case json.Number:
			visit(under, typed.String())
		case []any:
			for _, inner := range typed {
				walk(under, inner)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(typed)) {
				visit(under, key)
				walk(append(under, key), typed[key])
			}
		}
	}
	walk(nil, value)
}

// alphanumeric lowercases text and drops everything but letters and digits, so "T-6631"
// and "t6631" match.
func alphanumeric(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, text)
}
