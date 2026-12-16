package cli

import "testing"

type consoleResult struct{ out, err string }

// The expected values are what symfony/console v7.4.24's OutputFormatter
// (decoration off) printed or threw under PHP 8.5.13, with the environment
// of each row: the terminal's colour mode decides how a hex colour compares
// when a close tag pops it, and some terminals leave hyperlinks out of that
// comparison. Each row runs its messages through one formatter, in order,
// as artisan's output does.
func TestConsoleFormatter_AsSymfony(t *testing.T) {
	for _, c := range []struct {
		env  []string
		in   []string
		want []consoleResult
	}{
		{nil, []string{"plain title"}, []consoleResult{{out: "plain title"}}},
		{nil, []string{"<info>x</info> y"}, []consoleResult{{out: "x y"}}},
		{nil, []string{"a\\<b \\> c"}, []consoleResult{{out: "a<b > c"}}},
		{nil, []string{"<foo>bar</foo>"}, []consoleResult{{out: "<foo>bar</foo>"}}},
		{nil, []string{"<fg=red>r</>"}, []consoleResult{{out: "r"}}},
		{nil, []string{"<href=http://x>l</>"}, []consoleResult{{out: "l"}}},
		{nil, []string{"<b>t</b>"}, []consoleResult{{out: "<b>t</b>"}}},
		{nil, []string{"a<>b"}, []consoleResult{{out: "a<>b"}}},
		{nil, []string{"<error>e"}, []consoleResult{{out: "e"}}},
		{nil, []string{"</info>z"}, []consoleResult{{out: "z"}}},
		{nil, []string{"<error>", "</info>"}, []consoleResult{{out: ""}, {err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<error>", "</comment>"}, []consoleResult{{out: ""}, {err: "Incorrectly nested style tag found."}}},
		{nil, []string{"x\\y"}, []consoleResult{{out: "x\\y"}}},
		{nil, []string{"<INFO>u</Info>"}, []consoleResult{{out: "u"}}},
		{nil, []string{"\\<info>esc</info>"}, []consoleResult{{out: "<info>esc"}}},
		{nil, []string{"a\x00b"}, []consoleResult{{out: "a\\b"}}},
		{nil, []string{"<fg=nope>n</>"}, []consoleResult{{err: "Invalid \"nope\" color; expected one of (black, red, green, yellow, blue, magenta, cyan, white, default, gray, bright-red, bright-green, bright-yellow, bright-blue, bright-magenta, bright-cyan, bright-white)."}}},
		{nil, []string{"<bg=Blue>n</>"}, []consoleResult{{out: "n"}}},
		{nil, []string{"<fg=#ff0000>h</>"}, []consoleResult{{out: "h"}}},
		{nil, []string{"<fg=#ff00>h</>"}, []consoleResult{{err: "Invalid \"#ff00\" color."}}},
		{nil, []string{"<fg=#abc>h</fg=#aabbcc>"}, []consoleResult{{out: "h"}}},
		{nil, []string{"<fg=#zzzzzz>h</>"}, []consoleResult{{out: "h"}}},
		{nil, []string{"<options=bold,underscore>o</options=bold,underscore>"}, []consoleResult{{out: "o"}}},
		{nil, []string{"<options=bold,underscore>o</options=underscore,bold>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<options=bold, underscore>o</>"}, []consoleResult{{err: "Invalid option specified: \" underscore\". Expected one of (bold, underscore, blink, reverse, conceal)."}}},
		{nil, []string{"<options=bold,bold>o</options=bold>"}, []consoleResult{{out: "o"}}},
		{nil, []string{"<x=y;fg=nope>t</>"}, []consoleResult{{out: "<x=y;fg=nope>t"}}},
		{nil, []string{"<fg=nope;x=y>t</>"}, []consoleResult{{err: "Invalid \"nope\" color; expected one of (black, red, green, yellow, blue, magenta, cyan, white, default, gray, bright-red, bright-green, bright-yellow, bright-blue, bright-magenta, bright-cyan, bright-white)."}}},
		{nil, []string{"<fg=red;;bg=blue>t</>"}, []consoleResult{{out: "<fg=red;;bg=blue>t"}}},
		{nil, []string{"<fg=;bg=blue>t</>"}, []consoleResult{{out: "<fg=;bg=blue>t"}}},
		{nil, []string{"<fg=green>t</info>"}, []consoleResult{{out: "t"}}},
		{nil, []string{"<fg=red>t</info>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<info>t</fg=green>"}, []consoleResult{{out: "t"}}},
		{nil, []string{"<href=a\\>b>l</href=a\\>b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<a\\\nb>c"}, []consoleResult{{out: "<a\\\nb>c"}}},
		{nil, []string{"<a\\>b>c"}, []consoleResult{{out: "<a>b>c"}}},
		{nil, []string{"</a<b>c"}, []consoleResult{{out: "</a<b>c"}}},
		{nil, []string{"</a b>c"}, []consoleResult{{out: "</a b>c"}}},
		{nil, []string{"< info>c"}, []consoleResult{{out: "< info>c"}}},
		{nil, []string{"<1info>c"}, []consoleResult{{out: "<1info>c"}}},
		{nil, []string{"<info"}, []consoleResult{{out: "<info"}}},
		{nil, []string{"</"}, []consoleResult{{out: "</"}}},
		{nil, []string{"<"}, []consoleResult{{out: "<"}}},
		{nil, []string{"\\"}, []consoleResult{{out: "\\"}}},
		{nil, []string{"tail\\"}, []consoleResult{{out: "tail\\"}}},
		{nil, []string{"<info>a</><comment>b</></>"}, []consoleResult{{out: "ab"}}},
		{nil, []string{"<fg=default>d</>"}, []consoleResult{{out: "d"}}},
		{nil, []string{"<fg=bright-red>d</fg=bright-red>"}, []consoleResult{{out: "d"}}},
		{nil, []string{"<bg=gray>d</bg=gray>"}, []consoleResult{{out: "d"}}},
		{nil, []string{"<options=blink;fg=red>d</>"}, []consoleResult{{out: "d"}}},
		{nil, []string{"<foo bar=baz>x</>"}, []consoleResult{{out: "<foo bar=baz>x"}}},
		{nil, []string{"Mom & Dad <3"}, []consoleResult{{out: "Mom & Dad <3"}}},
		{nil, []string{"I <3 you </3"}, []consoleResult{{out: "I <3 you </3"}}},
		{nil, []string{"<\u00e9info>x"}, []consoleResult{{out: "<\u00e9info>x"}}},
		{nil, []string{"<fg=blac\u212a>x</>"}, []consoleResult{{err: "Invalid \"blac\u212a\" color; expected one of (black, red, green, yellow, blue, magenta, cyan, white, default, gray, bright-red, bright-green, bright-yellow, bright-blue, bright-magenta, bright-cyan, bright-white)."}}},
		{nil, []string{"<options=nope>x</>"}, []consoleResult{{err: "Invalid option specified: \"nope\". Expected one of (bold, underscore, blink, reverse, conceal)."}}},
		{nil, []string{" <info>This will delete 2 memories (before 2025</info>) and their media/clippings. Continue? (yes/no)</info> [<comment>no</comment>]:"}, []consoleResult{{out: " This will delete 2 memories (before 2025) and their media/clippings. Continue? (yes/no) [no]:"}}},
		{nil, []string{" <info>This will delete 2 memories (before 2025</comment>) and their media/clippings. Continue? (yes/no)</info> [<comment>no</comment>]:"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<comment>", "<info>Done.</info>", "</comment>x", "</comment>y"}, []consoleResult{{out: ""}, {out: "Done."}, {out: "x"}, {out: "y"}}},
		{nil, []string{"<fg=#FFF>w</fg=white>"}, []consoleResult{{out: "w"}}},
		{nil, []string{"<fg=#000>k</fg=black>"}, []consoleResult{{out: "k"}}},
		{nil, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{out: "h"}}},
		{nil, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{nil, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"TERM=xterm-256color"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"TERM=xterm-256color"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{out: "h"}}},
		{[]string{"TERM=xterm-256color"}, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"TERM=xterm-256color"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"COLORTERM=truecolor"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=truecolor"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=truecolor"}, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=truecolor"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"COLORTERM=nothing", "TERM=XTERM-TRUECOLOR"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=nothing", "TERM=XTERM-TRUECOLOR"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=nothing", "TERM=XTERM-TRUECOLOR"}, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"COLORTERM=nothing", "TERM=XTERM-TRUECOLOR"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"TERMINAL_EMULATOR=JetBrains-JediTerm"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{out: "h"}}},
		{[]string{"TERMINAL_EMULATOR=JetBrains-JediTerm"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"TERMINAL_EMULATOR=JetBrains-JediTerm"}, []string{"<href=a>l</href=b>"}, []consoleResult{{out: "l"}}},
		{[]string{"TERMINAL_EMULATOR=JetBrains-JediTerm"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"KONSOLE_VERSION=201100"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{out: "h"}}},
		{[]string{"KONSOLE_VERSION=201100"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"KONSOLE_VERSION=201100"}, []string{"<href=a>l</href=b>"}, []consoleResult{{out: "l"}}},
		{[]string{"KONSOLE_VERSION=201100"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"KONSOLE_VERSION=201101"}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{out: "h"}}},
		{[]string{"KONSOLE_VERSION=201101"}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"KONSOLE_VERSION=201101"}, []string{"<href=a>l</href=b>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"KONSOLE_VERSION=201101"}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
		{[]string{"IDEA_INITIAL_DIRECTORY="}, []string{"<fg=#800000>h</fg=#ff0000>"}, []consoleResult{{out: "h"}}},
		{[]string{"IDEA_INITIAL_DIRECTORY="}, []string{"<bg=#808080>h</bg=#7f7f7f>"}, []consoleResult{{err: "Incorrectly nested style tag found."}}},
		{[]string{"IDEA_INITIAL_DIRECTORY="}, []string{"<href=a>l</href=b>"}, []consoleResult{{out: "l"}}},
		{[]string{"IDEA_INITIAL_DIRECTORY="}, []string{"<fg=#123456>h</fg=#123456>"}, []consoleResult{{out: "h"}}},
	} {
		f := &consoleFormatter{env: c.env}
		for i, msg := range c.in {
			got, err := f.format(msg)
			var res consoleResult
			if err != nil {
				res.err = err.Error()
			} else {
				res.out = got
			}
			if res != c.want[i] {
				t.Errorf("env %q, message %d of %q: got %+v, want %+v", c.env, i, c.in, res, c.want[i])
			}
		}
	}
}
