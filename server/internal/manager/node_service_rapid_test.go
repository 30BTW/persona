package manager

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func unitWordGen() *rapid.Generator[string] {
	special := rapid.SampledFrom([]byte(` "'\%$=#;-	` + "\r\xff"))
	letter := rapid.SampledFrom([]byte("abnode/"))
	return rapid.Custom(func(t *rapid.T) string {
		return string(rapid.SliceOfN(rapid.OneOf(letter, special), 0, 12).Draw(t, "bytes"))
	})
}

func writeUnitWord(t *rapid.T, word string) string {
	const bare, double, single = 0, 1, 2
	if word == "" {
		return rapid.SampledFrom([]string{`""`, `''`}).Draw(t, "empty")
	}
	var b strings.Builder
	for rest := word; rest != ""; {
		n := rapid.IntRange(1, len(rest)).Draw(t, "piece")
		style := rapid.IntRange(bare, single).Draw(t, "style")
		quote := []string{"", `"`, `'`}[style]
		b.WriteString(quote)
		for _, c := range []byte(rest[:n]) {
			switch {
			case c == '%':
				b.WriteString("%%")
				continue
			case c == '\\', style == double && c == '"', style == single && c == '\'',
				style == bare && strings.IndexByte("\"' \t\r", c) >= 0:
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteString(quote)
		rest = rest[n:]
	}
	return b.String()
}

func writeUnitWords(t *rapid.T, words []string) string {
	space := rapid.StringOfN(rapid.SampledFrom([]rune(" \t")), 1, 3, -1)
	var b strings.Builder
	for i, word := range words {
		if i > 0 {
			b.WriteString(space.Draw(t, "space"))
		}
		b.WriteString(writeUnitWord(t, word))
	}
	return b.String()
}

func TestUnitWordsReadsBackWhatWasWritten(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		words := rapid.SliceOfN(unitWordGen(), 0, 6).Draw(t, "words")
		text := writeUnitWords(t, words)
		if got := unitWords(text); !slices.Equal(got, words) {
			t.Fatalf("unitWords(%q) = %q, want %q", text, got, words)
		}
	})
}

func TestUnitWordsOfAnyTextAreStable(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		text := rapid.OneOf(unitWordGen(), rapid.String()).Draw(t, "text")
		words := unitWords(text)
		if size := len(strings.Join(words, "")); size > len(text) {
			t.Fatalf("unitWords(%q) = %q, longer than its text", text, words)
		}
		quoted := make([]string, len(words))
		for i, word := range words {
			quoted[i] = systemdEnvQuote(word)
		}
		if again := unitWords(strings.Join(quoted, " ")); !slices.Equal(again, words) {
			t.Fatalf("unitWords(%q) = %q, then %q", text, words, again)
		}
	})
}

func TestResidentNodeHomeOfAnyUnit(t *testing.T) {
	others := rapid.Map(unitWordGen(), func(value string) string { return "OTHER_PERSONA_HOME=" + value })
	flags := rapid.SliceOfN(rapid.SampledFrom([]string{"--supervised", "--attachment", "PERSONA_HOME=/elsewhere", "a b"}), 0, 3)
	rapid.Check(t, func(t *rapid.T) {
		home := "/" + unitWordGen().Draw(t, "home")
		command := rapid.SampledFrom([]string{"node", "manager", "node --attach"}).Draw(t, "command")
		attach := rapid.Bool().Draw(t, "attach")

		start := append([]string{"/" + unitWordGen().Draw(t, "program"), command}, flags.Draw(t, "before")...)
		if attach {
			start = append(start, "--attach")
		}
		start = append(start, flags.Draw(t, "after")...)
		variables := append(rapid.SliceOfN(others, 0, 2).Draw(t, "variables before"), "PERSONA_HOME="+home)
		variables = append(variables, rapid.SliceOfN(others, 0, 2).Draw(t, "variables after")...)

		lines := rapid.Permutation([]string{
			"ExecStart=" + writeUnitWords(t, start),
			"Environment=" + writeUnitWords(t, variables),
			"Environment=" + writeUnitWords(t, rapid.SliceOfN(others, 0, 2).Draw(t, "more variables")),
			"#ExecStart=/opt/personad node --attach",
			";Environment=PERSONA_HOME=/commented",
			"Restart=always",
		}).Draw(t, "lines")
		unit := "[Service]\n" + strings.Join(lines, "\n") + "\n"

		want := ""
		if command == "node" && attach {
			want = home
		}
		if got := residentNodeHome(unit); got != want {
			t.Fatalf("residentNodeHome = %q, want %q, of\n%s", got, want, unit)
		}
	})
}

func TestResidentNodeHomeOfWrittenServices(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := nodeTarget{id: "m-1", service: "com.persona.manager-node.m-1", home: "/" + unitWordGen().Draw(t, "home")}
		if got := residentNodeHome(nodeUnit(n)); got != n.home {
			t.Fatalf("the unit's home = %q, want %q", got, n.home)
		}
		if got := residentNodeHome(nodePlist(n, "/home/me")); got != n.home {
			t.Fatalf("the agent's home = %q, want %q", got, n.home)
		}
		if got := residentNodeHome(serviceUnit(n.id, "/"+unitWordGen().Draw(t, "program"), n.home)); got != "" {
			t.Fatalf("a manager's own unit passes for the resident node of %q", got)
		}
	})
}
