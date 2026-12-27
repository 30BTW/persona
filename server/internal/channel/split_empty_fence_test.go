package channel

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestSplitNoSpuriousEmptyCodeBlocks(t *testing.T) {
	t.Run("long first line after opener emits no leading or trailing empty blocks", func(t *testing.T) {
		src := "```go\n" + strings.Repeat("x", 30) + "\n```"
		parts := Split(src, 25)
		want := []string{
			"```go\n" + strings.Repeat("x", 15) + "\n```",
			"```go\n" + strings.Repeat("x", 15) + "\n```",
		}
		if len(parts) != len(want) {
			t.Fatalf("Split returned %d parts: %q, want %d: %q", len(parts), parts, len(want), want)
		}
		for i := range want {
			if parts[i] != want[i] {
				t.Fatalf("part[%d] = %q, want %q", i, parts[i], want[i])
			}
		}
	})

	t.Run("prose before opener with over-long code line flushes prose cleanly", func(t *testing.T) {
		src := "Intro\n```go\n" + strings.Repeat("x", 30) + "\n```\nOutro"
		parts := Split(src, 25)
		if len(parts) == 0 || parts[0] != "Intro" {
			t.Fatalf("first piece = %q, want clean prose \"Intro\" without empty fence (all=%q)", parts[0], parts)
		}
		for i, p := range parts {
			if l := len([]rune(p)); l > 25 {
				t.Fatalf("part[%d] has %d runes, want <= 25: %q", i, l, p)
			}
			assertFencesBalanced(t, p)
			if p == "```go\n```" || p == "```go\n\n```" {
				t.Fatalf("spurious empty code block in part[%d]: %q (all=%q)", i, p, parts)
			}
		}
		if got := strings.ReplaceAll(reassemble(parts), "\n", ""); got != strings.ReplaceAll(src, "\n", "") {
			t.Fatalf("reassembled mismatch: got %q, want %q", got, src)
		}
	})

	t.Run("hard-cut line followed by next code line inserts no phantom blank line", func(t *testing.T) {
		src := "```go\n" + strings.Repeat("x", 30) + "\nnext\n```"
		parts := Split(src, 25)
		want := []string{
			"```go\n" + strings.Repeat("x", 15) + "\n```",
			"```go\n" + strings.Repeat("x", 15) + "\n```",
			"```go\nnext\n```",
		}
		if len(parts) != len(want) {
			t.Fatalf("got %d parts %q, want %d %q", len(parts), parts, len(want), want)
		}
		for i := range want {
			if parts[i] != want[i] {
				t.Fatalf("part[%d] = %q, want %q", i, parts[i], want[i])
			}
		}
	})

	t.Run("opener filling room degrades without emitting duplicate empty blocks", func(t *testing.T) {
		opener := "```" + strings.Repeat("a", 17)
		src := opener + "\nhello\n```"
		parts := Split(src, 25)
		for i, p := range parts {
			if l := len([]rune(p)); l > 25 {
				t.Fatalf("part[%d] has %d runes, want <= 25: %q", i, l, p)
			}
			if p == opener+"\n```" {
				t.Fatalf("spurious empty code block in part[%d]: %q (all=%q)", i, p, parts)
			}
		}
		joined := strings.Join(parts, "\n")
		if !strings.Contains(joined, opener) || !strings.Contains(joined, "hello") {
			t.Fatalf("lost content on degrade: %q", parts)
		}
	})

	t.Run("unclosed fence ending right on cut emits no dangling synthetic reopen", func(t *testing.T) {
		src := "```go\n" + strings.Repeat("x", 30) + "\n"
		parts := Split(src, 25)
		for i, p := range parts {
			if l := len([]rune(p)); l > 25 {
				t.Fatalf("part[%d] has %d runes, want <= 25: %q", i, l, p)
			}
			if p == "```go" || p == "```go\n```" {
				t.Fatalf("dangling or empty fence piece[%d]: %q (all=%q)", i, p, parts)
			}
		}
		if strings.Count(strings.Join(parts, ""), "x") != 30 {
			t.Fatalf("lost content: %q", parts)
		}
	})

	t.Run("blank line at fence split seam emits no empty code block", func(t *testing.T) {
		src := "```\na\na\n\npp"
		parts := Split(src, 10)
		for i, p := range parts {
			if l := len([]rune(p)); l > 10 {
				t.Fatalf("part[%d] has %d runes, want <= 10: %q", i, l, p)
			}
			if p == "```\n```" {
				t.Fatalf("spurious empty code block in part[%d]: %q (all=%q)", i, p, parts)
			}
		}
		if strings.Count(strings.Join(parts, ""), "a") != 2 || !strings.Contains(strings.Join(parts, ""), "pp") {
			t.Fatalf("lost content: %q", parts)
		}
	})

	t.Run("explicit empty code block in input is preserved", func(t *testing.T) {
		src := strings.Repeat("p", 20) + "\n```go\n```\n" + strings.Repeat("q", 20)
		parts := Split(src, 25)
		found := false
		for _, p := range parts {
			if strings.Contains(p, "```go\n```") {
				found = true
			}
		}
		if !found {
			t.Fatalf("explicit empty code block was dropped: %q", parts)
		}
	})
}

func TestSplitMarkdownRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(10, 80).Draw(t, "n")
		numBlocks := rapid.IntRange(1, 4).Draw(t, "blocks")
		var b strings.Builder
		hasExplicitEmptyFence := false
		for i := range numBlocks {
			if i > 0 {
				b.WriteByte('\n')
			}
			if rapid.Bool().Draw(t, "is_code") {
				mark := rapid.SampledFrom([]string{"```", "~~~", "````"}).Draw(t, "mark")
				info := rapid.SampledFrom([]string{"", "go", "json", "text"}).Draw(t, "info")
				b.WriteString(mark + info + "\n")
				lines := rapid.IntRange(1, 4).Draw(t, "code_lines")
				for range lines {
					w := rapid.IntRange(1, 50).Draw(t, "line_len")
					ch := rapid.SampledFrom([]string{"a", "字", "x ", "1"}).Draw(t, "ch")
					b.WriteString(strings.Repeat(ch, w))
					b.WriteByte('\n')
				}
				if rapid.Bool().Draw(t, "closed") {
					b.WriteString(mark)
				}
			} else {
				w := rapid.IntRange(1, 45).Draw(t, "prose_len")
				ch := rapid.SampledFrom([]string{"p", "文", "w "}).Draw(t, "pch")
				b.WriteString(strings.Repeat(ch, w))
			}
		}
		src := b.String()
		parts := Split(src, n)
		if len(parts) == 0 {
			t.Fatal("Split returned no parts")
		}
		for i, p := range parts {
			if l := len([]rune(p)); l > n && strings.TrimSpace(src) != "" {
				t.Fatalf("n=%d part[%d] exceeded limit (%d > %d): %q", n, i, l, n, p)
			}
			if !hasExplicitEmptyFence {
				lines := strings.Split(p, "\n")
				if len(lines) == 2 {
					m1, _, _ := fenceLine(lines[0])
					m2, _, bare2 := fenceLine(lines[1])
					if m1 != "" && m2 != "" && m1[0] == m2[0] && len(m2) >= len(m1) && bare2 {
						t.Fatalf("n=%d emitted spurious empty code block in part[%d]: %q (all=%q, src=%q)", n, i, p, parts, src)
					}
				}
			}
		}
	})
}
