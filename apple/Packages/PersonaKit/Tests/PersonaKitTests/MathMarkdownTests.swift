import Foundation
import Testing
@testable import PersonaKit

struct MathMarkdownTests {
    @Test func displayBlocksBecomeMathFences() {
        #expect(MathMarkdown.rewrite("前\n$$\na^2 + b^2 = c^2\n$$\n后") == "前\n```math\na^2 + b^2 = c^2\n```\n后")
        #expect(MathMarkdown.rewrite("\\[\n\\int_0^1 x\\,dx\n\\]") == "```math\n\\int_0^1 x\\,dx\n```")
        #expect(MathMarkdown.rewrite("$$E = mc^2$$") == "```math\nE = mc^2\n```")
        #expect(MathMarkdown.rewrite("  $x^2$  ") == "```math\nx^2\n```") // a line that is one formula
    }

    @Test func inlineFormulasBecomeImages() {
        let out = MathMarkdown.rewrite("面积是 $\\pi r^2$，周长 \\(2\\pi r\\)。")
        #expect(out == "面积是 ![\\pi r^2](\(MathMarkdown.url("\\pi r^2")))，周长 ![2\\pi r](\(MathMarkdown.url("2\\pi r")))。")
        let url = URL(string: MathMarkdown.url("\\frac{a}{b} [x]"))!
        #expect(MathMarkdown.tex(url) == "\\frac{a}{b} [x]")
        #expect(MathMarkdown.rewrite("集合 $[0, 1]$ 上").contains("![(0, 1)]("))
    }

    @Test func dollarsThatAreMoney() {
        for text in ["花了 $5 和 $10", "$5-$10 之间", "价格 $ 5 $", "转义 \\$x\\$ 不算", "a $ b", "大约 $10 一个月：$ 左右"] {
            #expect(MathMarkdown.rewrite(text) == text, "\(text)")
        }
    }

    @Test func moneyThenAFormula() {
        let out = MathMarkdown.rewrite("大约 $10 一个月，公式是 $x^2$。")
        #expect(out == "大约 $10 一个月，公式是 ![x^2](\(MathMarkdown.url("x^2")))。")
        #expect(MathMarkdown.rewrite("单位 $\\text{米}$ 可以").contains("persona-math:"))
    }

    @Test func codeIsLeftAlone() {
        let md = "用 `$x$` 写公式\n```\n$$\nnot math\n$$\n```\n    $y$ 缩进的代码"
        #expect(MathMarkdown.rewrite(md) == md)
        #expect(MathMarkdown.rewrite("没有公式的文字") == "没有公式的文字")
    }

    @Test func unclosedBlockStaysAsItWas() {
        #expect(MathMarkdown.rewrite("$$\na + b\n还没写完") == "$$\na + b\n还没写完")
    }

    /// A table's cells end at each `|`, before anything in them is read, so a `$` never pairs with one in another cell.
    @Test func aDollarInATableStaysInItsCell() {
        let divider = "|---|---|"
        for table in [
            "| 真实成本 ($) | **ΔF1/$** |\n\(divider)\n| 0.42 | +0.003 |",
            "| Plan | Notes |\n\(divider)\n| ($) monthly | yearly/$ |",
            "Cost ($) | Gain/$\n---|---\n1 | 2",
            "> | Cost ($) | Gain/$ |\n> |---|---|\n> | a ($) | b/$ |",
            "- | Cost ($) | Gain/$ |\n  |---|---|\n  | a ($) | b/$ |",
            "Prices:\n| Cost ($) | Gain/$ |\n| :-- | --: |\n| `a ($)` | b/$ |",
            "$a | b$\n---|---\n$c | d$",
        ] {
            #expect(MathMarkdown.rewrite(table) == table, "\(table)")
        }
    }

    @Test func aFormulaInATableCellIsStillOne() {
        let md = "| Area | **Cost ($)** | Note |\n|---|---|---|\n| $x^2$ | **is $y$ now** | per/$ |\n| \\(z\\) | $5 | $6 |"
        #expect(MathMarkdown.rewrite(md) == "| Area | **Cost ($)** | Note |\n|---|---|---|\n| \(img("x^2")) | **is** \(img("y")) **now** | per/$ |\n| \(img("z")) | $5 | $6 |")
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n| `x | $y$` |") == "| a | b |\n|---|---|\n| `x | \(img("y"))` |", "a `|` ends a cell in code too")
        // An escaped `|` does not end a cell, nor does one after two backslashes (`| one\\|two | c |` has two cells in cmark-gfm).
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n| $p\\\\|q$ | c |").hasSuffix(" | c |"))
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n| $p\\\\|q$ | c |").contains(MathMarkdown.scheme))
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n| $p\\|q$ | c |") == "| a | b |\n|---|---|\n| \(img("p\\|q")) | c |")
    }

    /// Two shell variables in a line are no formula, in a list item's own code block too, which many write with four spaces where the
    /// parser wants more and reads text.
    @Test func shellVariablesAreNoFormula() {
        for text in ["1. Add this:\n\n    export PATH=$HOME/bin:$PATH", "- Set\n    - $FOO/$BAR", "cp $SRC/a.txt,$DST", "say \"$A\"$B", "${A}-${B}", "$user@$host:$port"] {
            #expect(MathMarkdown.rewrite(text) == text)
        }
        for tex in ["n", "x_1", "f(x)", "a/b"] { #expect(MathMarkdown.rewrite("the $\(tex)$th one").contains(MathMarkdown.scheme)) }
    }

    /// Thousands of list markers on one line: the parser stops at a hundred.
    @Test func manyMarkersOnALineTakeNoTime() {
        let line = String(repeating: "- ", count: 10_000) + "$x$", start = ContinuousClock.now
        #expect(MathMarkdown.rewrite(line).contains(MathMarkdown.scheme))
        #expect(MathMarkdown.rewrite(String(repeating: "> ", count: 10_000) + "$x$").contains(MathMarkdown.scheme))
        #expect(ContinuousClock.now - start < .seconds(5))
        #expect(MathMarkdown.rewrite("- \n      a $x$") == "- \n      a $x$", "an item with nothing in it but a space")
        #expect(MathMarkdown.rewrite("> $$\n> x\n> $$.\n> where $m$ is mass").contains(MathMarkdown.scheme))
    }

    /// A table under a list item's text or in a quote: the parser takes a paragraph's line wherever it stands, a delimiter row
    /// only in the paragraph's own item and quote. Each of these was put to cmark-gfm, as were thousands of random documents.
    @Test func aTableIsWhereTheParserSeesOne() {
        let row = "| $p|q$ | c |"
        for text in ["- note\n| a | b |\n|---|---|\n" + row, "> note\n| a | b |\n|---|---|\n" + row, "- note\n" + row + "\n|---|---|---|",
                     "- note\n  | a | b |\n|---|---|\n" + row, "| a | b |\n|---|---|\n10. so " + row, "a | b\n|---|---|---|\n" + row + "\n|---|---|---|",
                     "> note\n  " + row + "\n> |---|---|---|", "note\n    " + row] {
            #expect(MathMarkdown.rewrite(text) == text.replacingOccurrences(of: "$p|q$", with: img("p|q")), "no table: \(text)")
        }
        for table in ["- note\n" + row + "\n  |---|---|---|", "- note\n  " + row + "\n  |---|---|---|", "> note\n" + row + "\n> |---|---|---|",
                      "1. note\n\n   | a | b |\n   |---|---|\n   " + row, "- a\n  - | a | b |\n    |---|---|\n    " + row, "note\n" + row + "\n|---|---|---|"] {
            #expect(MathMarkdown.rewrite(table) == table, "a table: \(table)")
        }
    }

    /// A formula's own fence stands at the start of its line and would end the list it is in: one as deep as an item's text in
    /// four columns stays as written, and what follows it stays in the item.
    @Test func displayMathDeepInAnItemLeavesTheItemWhole() {
        #expect(MathMarkdown.rewrite("- **Energy:**\n    $$E = mc^2$$\n    where $m$ is the mass.") == "- **Energy:**\n    $$E = mc^2$$\n    where \(img("m")) is the mass.")
        #expect(MathMarkdown.rewrite("1.  Step\n\n    $$x$$\n\n    so $y$ holds") == "1.  Step\n\n    $$x$$\n\n    so \(img("y")) holds")
        #expect(MathMarkdown.rewrite("1.  $$\n    x = 1\n    $$\n\nSo $y$ holds.") == "1.  $$\n    x = 1\n    $$\n\nSo \(img("y")) holds.")
        for whole in ["- $$\n  x = $a$\n  $$\n\nSo", "- a\n    $$\n    x = $a$\n    $$\n\nSo", "- a\n    $$f = \\text{if $x$}$$\n\nSo", "> \\[\n> x\n> \\]\n\nSo"] {
            #expect(MathMarkdown.rewrite(whole + " $y$ holds.") == whole + " \(img("y")) holds.", "\(whole)")
        }
        // It ends in a quote too, and with the paragraph where it stands left of its item.
        let quote = "> $$\n> E = mc^2\n> $$\n> where "
        #expect(MathMarkdown.rewrite(quote + "$m$ is\n>\n> and $c$") == quote + "\(img("m")) is\n>\n> and \(img("c"))")
        let left = "1. a\n  1. b\n    $$\n    x\n    $$\n\n    so $z$ holds"
        #expect(MathMarkdown.rewrite(left) == left)
        #expect(MathMarkdown.rewrite("words\n    $$\nnever closed\n\nso $z$ holds").hasSuffix("so \(img("z")) holds"))
        // Less deep it is a fence as before, and the list is over: four columns are code then.
        #expect(MathMarkdown.rewrite("- a\n  $$x$$\n\n    so $y$") == "- a\n```math\nx\n```\n\n    so $y$")
    }

    /// Code behind a list or quote marker is code, until its fence or its item ends, and so is a block of HTML.
    @Test func codeBehindAMarkerIsLeftAlone() {
        for code in ["1.  ```bash\n    export PATH=\"$HOME/bin:$PATH\"\n    ```", "- ```\n  a $x$ b\n  ```", "> ```\n> a $x$ b\n> ```", "- ~~~\n  $$\n  ~~~",
                     "<div>\n    $x$ text\n- $y$\n</div>", "1.\n\n    a $x$"] {
            #expect(MathMarkdown.rewrite(code) == code, "\(code)")
            #expect(MathMarkdown.rewrite(code + "\n\nso $z$ holds").hasSuffix("\n\nso \(img("z")) holds"), "after \(code)")
        }
        #expect(MathMarkdown.rewrite("- ```\n  a $x$\nso $z$ holds").hasSuffix("\nso \(img("z")) holds"), "the item ends, and the code with it")
        // Code written left of its item ends the item for the parser: what follows four columns deep is code then.
        let left = "1.  Make it:\n\n    ```python\ndef f($a, $b):\n    ```\n\n    where $x$ is it."
        #expect(MathMarkdown.rewrite(left) == left)
        #expect(MathMarkdown.rewrite("<table_name> costs $x$") == "<table_name> costs \(img("x"))", "no page's own tag")
        #expect(MathMarkdown.rewrite("Title\n===\n    a $x$") == "Title\n===\n    a $x$", "code under a heading")
    }

    /// Indented code is measured from the item it is in, and never starts in a paragraph.
    @Test func aFormulaInANestedItemIsNotCode() {
        #expect(MathMarkdown.rewrite("- a\n  - b\n    - c $x$") == "- a\n  - b\n    - c " + img("x"))
        #expect(MathMarkdown.rewrite("10. a\n    b $x$\n\n    c $y$") == "10. a\n    b \(img("x"))\n\n    c " + img("y"))
        for code in ["    a $x$", "- a\n\n      b $x$", ">     a $x$", "text\n\n\ta $x$", "-     a $x$"] { #expect(MathMarkdown.rewrite(code) == code, "\(code)") }
    }

    @Test func aPipeOutsideATableIsPartOfTheFormula() {
        #expect(MathMarkdown.rewrite("so $|x|$ holds") == "so \(img("|x|")) holds")
        #expect(MathMarkdown.rewrite("$|x|$") == "```math\n|x|\n```")
        for after in ["\n$|x|$ again", "---\n$|x|$ again", "- $|x|$ again", "## $|x|$ again", "> $|x|$ again"] { // the table is over
            let md = "| a | b |\n|---|---|\n| 1 | 2 |\n" + after
            #expect(MathMarkdown.rewrite(md) == md.replacingOccurrences(of: "$|x|$", with: img("|x|")), "\(after)")
        }
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n$$|x|$$").hasSuffix("\n```math\n|x|\n```"))
        #expect(MathMarkdown.rewrite("| a | b |\n|---|---|\n$$y$$\nwhere $|x|$ holds").hasSuffix("```\nwhere \(img("|x|")) holds"))
        // As cmark-gfm reads them: indented code is no header, no delimiter row and no row, and a list item's table is over with it.
        for before in ["    | h | h |\n|---|---|", "| h | h |\n    |---|---|", "| a | b |\n|---|---|\n| 1 | 2 |\n    code | here",
                       "- | a | b |\n  |---|---|\n  | 1 | 2 |", "- | a | b |\n|---|---|"] {
            #expect(MathMarkdown.rewrite(before + "\n$|x|$ holds") == before + "\n\(img("|x|")) holds", "\(before)")
        }
        #expect(MathMarkdown.rewrite("| one | two |\n|---|\n$|x|$ here").contains(img("|x|")), "a delimiter row of another width makes no table")
        #expect(MathMarkdown.rewrite("Title | x\n---\n$|x|$ here").contains(img("|x|")), "a heading's underline")
    }

    // #36113: MarkdownUI drops an inline image inside bold, italics, strikethrough or a link; the formula comes out of it.
    private func img(_ tex: String) -> String { "![\(tex)](\(MathMarkdown.url(tex)))" }

    @Test func formulasComeOutOfBoldItalicsStrikethroughAndLinks() {
        #expect(MathMarkdown.rewrite("**粗体里的 $L_i$** 和") == "**粗体里的** \(img("L_i")) 和")
        #expect(MathMarkdown.rewrite("**a $x$ b**") == "**a** \(img("x")) **b**")
        #expect(MathMarkdown.rewrite("写法：*斜体里的 $x_i^2$*、") == "写法：*斜体里的* \(img("x_i^2"))、")
        #expect(MathMarkdown.rewrite("_italic $x$_ end") == "_italic_ \(img("x")) end")
        #expect(MathMarkdown.rewrite("~~删除线里的 $K$~~、") == "~~删除线里的~~ \(img("K"))、")
        #expect(MathMarkdown.rewrite("[链接里的 $B_{kv}$](https://example.com/budget)、")
                == "[链接里的](https://example.com/budget) \(img("B_{kv}"))、")
        #expect(MathMarkdown.rewrite("**$\\frac{a}{b}$** 单独加粗") == "\(img("\\frac{a}{b}")) 单独加粗")
        #expect(MathMarkdown.rewrite("**$a$ 和 $b$**") == "\(img("a")) **和** \(img("b"))")
    }

    @Test func liftedFormulasAreAtTheTopLevelAndTheWordsKeepTheirStyle() throws {
        let lines = ["**a *b $x$ c* d**", "***粗斜体 $x$ 里***", "**加粗 [链接 $x$ 里](https://example.com) 外**",
                     "- **列表项 $L_i$**：说明", "前 ~~删 **粗 $K$** 线~~ 后", "**粗体里的 \\(B_{kv}\\)** 和"]
        for line in lines {
            let parsed = try AttributedString(markdown: MathMarkdown.rewrite(line),
                                              options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
            var formulas = 0
            for run in parsed.runs {
                let text = String(parsed[run.range].characters)
                if run.imageURL?.scheme == MathMarkdown.scheme {
                    formulas += 1
                    #expect(run.inlinePresentationIntent?.isDisjoint(with: [.emphasized, .stronglyEmphasized, .strikethrough]) ?? true,
                            "\(line): the formula is still in \(String(describing: run.inlinePresentationIntent))")
                    #expect(run.link == nil, "\(line): the formula is still in a link")
                } else {
                    #expect(!text.contains("*") && !text.contains("~~"), "\(line): a delimiter shows as text: \(text)")
                }
            }
            #expect(formulas == 1, "\(line)")
        }
        // The words around the formula keep their styles.
        let parsed = try AttributedString(markdown: MathMarkdown.rewrite("**a *b $x$ c* d**"),
                                          options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
        let styled = parsed.runs.filter { $0.imageURL == nil }.map { (String(parsed[$0.range].characters), $0.inlinePresentationIntent ?? []) }
        #expect(styled.contains { $0.0.contains("a") && $0.1.contains(.stronglyEmphasized) })
        #expect(styled.contains { $0.0.contains("b") && $0.1.isSuperset(of: [.stronglyEmphasized, .emphasized]) })
        #expect(styled.contains { $0.0.contains("c") && $0.1.isSuperset(of: [.stronglyEmphasized, .emphasized]) })
        #expect(styled.contains { $0.0.contains("d") && $0.1.contains(.stronglyEmphasized) })
    }

    @Test func spansWithoutAFormulaAndWhatIsNoSpanStayAsWritten() {
        for (line, formula) in [("**粗** 和 $x$", "x"), ("* 列表 $x$", "x"), ("`**$y$**` 和 $x$", "x"), ("\\*\\*不是粗体 $x$\\*\\*", "x"),
                                ("![图 $x$](a.png) 和 $x$", "x"), ("a * b $x$ c * d", "x"), ("$a_1$ 和 _b_ 和", "a_1")] {
            #expect(MathMarkdown.rewrite(line) == line.replacingOccurrences(of: "$\(formula)$", with: img(formula)), "\(line)")
        }
        #expect(MathMarkdown.rewrite("花了 **$5 和 $10**") == "花了 **$5 和 $10**")
    }

}
