package tgcall

import (
	"strings"
	"unicode"
)

type commandKind int

const (
	commandNone commandKind = iota
	commandDigits
	commandHangup
	commandHelp
	commandCall
)

// command is what a chat message from the contact asks for.
type command struct {
	kind commandKind
	// keys holds the DTMF digits to send; ',' is a one-second pause.
	keys string
	// number is who a call command wants to dial. It is empty when the
	// command came without a usable number.
	number string
}

var hangupWords = map[string]struct{}{
	"hangup": {}, "hang up": {}, "bye": {}, "end": {}, "h": {},
}

var helpWords = map[string]struct{}{
	"help": {}, "?": {}, "？": {}, "start": {},
}

var callWords = map[string]struct{}{"call": {}, "dial": {}}

const (
	maxDialDigits = 32
	// A bare number shorter than this is taken for keys, not for someone to
	// call, when the bridge suggests the call command.
	minSuggestedDialDigits = 3
)

// dialNumber reads a phone number the way people write one: an optional
// leading +, digits, and spaces, dashes or brackets between them.
func dialNumber(text string) (string, bool) {
	var number strings.Builder
	digits := 0
	for _, char := range strings.TrimSpace(text) {
		switch {
		case char >= '０' && char <= '９': // full-width digits from CJK input methods
			char = '0' + (char - '０')
			fallthrough
		case char >= '0' && char <= '9':
			number.WriteRune(char)
			digits++
		case (char == '+' || char == '＋') && number.Len() == 0:
			number.WriteByte('+')
		case char == '-', char == '(', char == ')', unicode.IsSpace(char):
		default:
			return "", false
		}
	}
	if digits == 0 || digits > maxDialDigits {
		return "", false
	}
	return number.String(), true
}

// parseCall reads "call <number>". A message that only happens to start with
// the word, such as "call me at 5", is not a command; written with a slash it
// is one, and a missing or unusable number is then answered with the usage.
func parseCall(text string) (command, bool) {
	slashed := strings.HasPrefix(text, "/")
	word, rest, _ := strings.Cut(strings.TrimPrefix(text, "/"), " ")
	if _, ok := callWords[strings.ToLower(word)]; !ok {
		return command{}, false
	}
	if number, ok := dialNumber(rest); ok {
		return command{kind: commandCall, number: number}, true
	}
	if slashed {
		return command{kind: commandCall}, true
	}
	return command{}, false
}

// parseCommand reads a chat message. Digits, * and # are DTMF keys; spaces and
// dashes between them are ignored so "1 2 3" and "400-800" work; a comma or
// the letters p/w pause for a second, as on a phone dial pad.
func parseCommand(text string) command {
	text = strings.TrimSpace(text)
	normalized := strings.ToLower(strings.TrimPrefix(text, "/"))
	if _, ok := hangupWords[normalized]; ok {
		return command{kind: commandHangup}
	}
	if _, ok := helpWords[normalized]; ok {
		return command{kind: commandHelp}
	}
	if call, ok := parseCall(text); ok {
		return call
	}
	keys := make([]byte, 0, len(text))
	digits := 0
	for _, char := range text {
		switch {
		case char >= '0' && char <= '9', char == '*', char == '#':
			keys = append(keys, byte(char))
			digits++
		case char >= '０' && char <= '９': // full-width digits from CJK input methods
			keys = append(keys, byte('0'+(char-'０')))
			digits++
		case char == '＊':
			keys = append(keys, '*')
			digits++
		case char == '＃':
			keys = append(keys, '#')
			digits++
		case char == ',', char == '，', char == 'p', char == 'P', char == 'w', char == 'W':
			keys = append(keys, ',')
		case char == '-', char == '(', char == ')', unicode.IsSpace(char):
		default:
			return command{kind: commandNone}
		}
	}
	if digits == 0 || digits > maxDigitsPerMessage {
		return command{kind: commandNone}
	}
	return command{kind: commandDigits, keys: strings.Trim(string(keys), ",")}
}
