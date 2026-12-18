package output

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitize(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		input string
		want  string
	}{
		"plain text":                {"hello world", "hello world"},
		"keeps newline and tab":     {"a\tb\nc", "a\tb\nc"},
		"keeps unicode":             {"héllo 日本", "héllo 日本"},
		"drops escape":              {"\x1b[31mred\x1b[0m", "[31mred[0m"},
		"drops osc title":           {"\x1b]0;pwned\x07text", "]0;pwnedtext"},
		"drops carriage return":     {"safe\rfake", "safefake"},
		"drops backspace and bell":  {"a\x08b\x07", "ab"},
		"drops delete":              {"a\x7fb", "ab"},
		"drops c1 control":          {"a\u009bb", "ab"},
		"drops bidi override":       {"a\u202eb", "ab"},
		"drops line separator":      {"a\u2028b", "ab"},
		"keeps non control latin 1": {" é", " é"},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, Sanitize(testCase.input))
		})
	}
}

func TestSanitizeKeepingColors(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		input string
		want  string
	}{
		"plain text":                 {"hello world", "hello world"},
		"keeps color":                {"\x1b[31mred\x1b[0m", "\x1b[31mred\x1b[0m"},
		"keeps compound color":       {"\x1b[1;38;5;208mbold\x1b[m", "\x1b[1;38;5;208mbold\x1b[m"},
		"drops cursor move":          {"\x1b[2Aup", "[2Aup"},
		"drops clear screen":         {"\x1b[2Jclear", "[2Jclear"},
		"drops osc clipboard":        {"\x1b]52;c;cHdu\x07text", "]52;c;cHdutext"},
		"drops unterminated":         {"end\x1b[31", "end[31"},
		"resets a style left open":   {"\x1b[31mred", "\x1b[31mred\x1b[0m"},
		"keeps a closed style":       {"\x1b[8mhidden\x1b[m shown", "\x1b[8mhidden\x1b[m shown"},
		"drops escape before color":  {"\x1b\x1b[32mgreen\x1b[0m", "\x1b[32mgreen\x1b[0m"},
		"drops carriage return":      {"safe\rfake", "safefake"},
		"drops bidi override":        {"a\u202eb", "ab"},
		"keeps newline and unicode":  {"héllo\n日本", "héllo\n日本"},
		"replaces invalid utf8 byte": {"a\xffb", "a\ufffdb"},
	}

	for intention, testCase := range cases {
		t.Run(intention, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, testCase.want, sanitizeKeepingColors(testCase.input))
		})
	}
}

func TestOutputterWriteSanitizes(t *testing.T) {
	// not parallel, it swaps the default printer
	original := defaultPrinter

	t.Cleanup(func() { defaultPrinter = original })

	var stdout, stderr bytes.Buffer

	defaultPrinter = newPrinter(&stdout, &stderr)

	go defaultPrinter.start()

	written, err := NewOutputter("").Write([]byte("hello \x1b]0;pwned\x07world\n"))

	Close()
	<-Done()

	require.NoError(t, err)
	assert.Equal(t, len("hello \x1b]0;pwned\x07world\n"), written)
	assert.Equal(t, "hello ]0;pwnedworld\n", stdout.String())
	assert.Empty(t, stderr.String())
}

func TestSendSanitizesKeepingColors(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	instance := newPrinter(&stdout, &stderr)

	go instance.start()

	instance.send(event{std: true, prefix: "\x1b[34m[ctx]\x1b[0m\x1b[2J ", message: "\x1b[32mpod\x1b]0;pwned\x07\x1b[0m"})
	instance.send(event{message: "info\x1b[1A"})

	instance.close()
	<-instance.done

	assert.Equal(t, "\x1b[32mpod]0;pwned\x1b[0m\n", stdout.String())
	assert.Equal(t, "\x1b[34m[ctx]\x1b[0m[2J info[1A\n", stderr.String())
}
