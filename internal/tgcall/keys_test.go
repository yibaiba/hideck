package tgcall

import "testing"

func TestChatMessagesBecomeKeysAndCommands(t *testing.T) {
	cases := []struct {
		text string
		kind commandKind
		keys string
	}{
		{"1", commandDigits, "1"},
		{"123#", commandDigits, "123#"},
		{" 1 2 3 ", commandDigits, "123"},
		{"400-800-1234", commandDigits, "4008001234"},
		{"*100#", commandDigits, "*100#"},
		{"1,2", commandDigits, "1,2"},
		{"1p2w3", commandDigits, "1,2,3"},
		{",1,", commandDigits, "1"},
		{"１２３＃＊", commandDigits, "123#*"},
		{"1，2", commandDigits, "1,2"},
		{"/hangup", commandHangup, ""},
		{"hangup", commandHangup, ""},
		{"Hang Up", commandHangup, ""},
		{"h", commandHangup, ""},
		{"/help", commandHelp, ""},
		{"/start", commandHelp, ""},
		// Commands are English only.
		{"挂断", commandNone, ""},
		{"帮助", commandNone, ""},
		{"你好", commandNone, ""},
		{"call me at 5", commandNone, ""},
		{"", commandNone, ""},
		{",", commandNone, ""},
		{"1a", commandNone, ""},
	}
	for _, current := range cases {
		got := parseCommand(current.text)
		if got.kind != current.kind || got.keys != current.keys {
			t.Errorf("parseCommand(%q) = kind %d keys %q, want kind %d keys %q",
				current.text, got.kind, got.keys, current.kind, current.keys)
		}
	}
	long := make([]byte, maxDigitsPerMessage+1)
	for index := range long {
		long[index] = '7'
	}
	if got := parseCommand(string(long)); got.kind != commandNone {
		t.Fatal("an over-long digit string must not be played")
	}
}

func TestCallCommandsNameWhoToDial(t *testing.T) {
	cases := []struct {
		text   string
		kind   commandKind
		number string
	}{
		{"/call 13800138000", commandCall, "13800138000"},
		{"call 10086", commandCall, "10086"},
		{"/CALL 10086", commandCall, "10086"},
		{"/dial +86 138-0013-8000", commandCall, "+8613800138000"},
		{"dial (03) 1234 5678", commandCall, "0312345678"},
		{"/call １１０", commandCall, "110"},
		{"/call ＋81 90 1234 5678", commandCall, "+819012345678"},
		// A slash command without a usable number is still the command, so it
		// can be answered with the usage.
		{"/call", commandCall, ""},
		{"/call me", commandCall, ""},
		{"/call *100#", commandCall, ""},
		{"/call 12+34", commandCall, ""},
		// Without the slash, only a number makes it a command.
		{"call", commandNone, ""},
		{"call me at 5", commandNone, ""},
		{"calling 10086", commandNone, ""},
		{"/caller 10086", commandNone, ""},
	}
	for _, current := range cases {
		got := parseCommand(current.text)
		if got.kind != current.kind || got.number != current.number {
			t.Errorf("parseCommand(%q) = kind %d number %q, want kind %d number %q",
				current.text, got.kind, got.number, current.kind, current.number)
		}
	}
	long := make([]byte, maxDialDigits+1)
	for index := range long {
		long[index] = '7'
	}
	if got := parseCommand("/call " + string(long)); got.kind != commandCall || got.number != "" {
		t.Fatalf("an over-long number must not be dialed, got %+v", got)
	}
}
