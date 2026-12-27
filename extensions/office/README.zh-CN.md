# Office 文件

[English](README.md) · [扩展开发](../../docs/development.md) · [安装](../../docs/installation.md)

官方扩展提供 `persona-office` 技能，可将 Markdown、JSON 和 CSV 生成为 Word、PowerPoint 和 Excel 文件，也能检查已有的 Office 文件。程序随技能提供，在本机运行，无需安装 Office、Python 或 Node。

| 扩展点 | 贡献 | 行为 |
| --- | --- | --- |
| `skills` | `persona-office` | skill（`skills/persona-office/SKILL.md`）和它的程序 `office`，每个平台一份；`agents: true`。 |

## 谁能用

- **助手**，在运行助手的那台电脑上。
- **Persona 在每台电脑上启动的 Claude Code Agent**（`skills[].agents`）：每个 node 把 skill 写进给这些 Agent 加载的插件。
- Codex 和其他运行时不包括：Persona 还没有给它们按会话加 skills 目录的办法。你自己打开的会话也不受影响：不会写进你自己的 Claude Code 或 Codex skills 目录。

## 要求

- Persona hub 包含 nwverse/persona#20936，构建号 `202612021428` 或更新（`engines.persona`）；更老的 hub 看不到这个包。
- **从官方市场安装**时，本包的 skill 替代内置 `persona-office` 给助手和 Agent 使用，它的程序运行时不弹审批卡，但只限于 node 写入的那个确切路径，并且只在那份副本仍与 hub 授予的摘要一致时（`Bash(<skill>/bin/office *)`，直接运行程序，中间不经过 shell）。改过、挪过或经链接访问的副本，和其他命令一样要审批。
- **从别处安装**（本地上传、私有市场）或在 `personad extension dev` 下，本包不获授予：内置 skill 继续叫 `persona-office`，本包的 skill 不进去（这个名字是保留的）。
- 关掉本包或它的 skill、或卸载本包，授予就结束，下次同步时内置的回来。过渡期间 `personad office` 仍留在 hub 里，所以授予还没到的地方内置 skill 照常可用。
- 已有的 hub 不会自动安装本包，要从市场安装。

## 命令

程序是 `<skill 目录>/bin/office`（Windows 上是 `bin/office.exe`；那里的路径用 / 分隔，比如 `C:/…`，Git Bash 会吃掉反斜杠），命令和参数与 `personad office` 相同：

| 命令 | 做什么 |
| --- | --- |
| `office docx <file.md> [-o out.docx] [--title T]` | Word 文档，A4 |
| `office pptx <file.md> [-o out.pptx] [--title T]` | 16:9 演示文稿 |
| `office xlsx <file.json\|file.csv> [-o out.xlsx]` | Excel 工作簿；公式的值算好写进文件，预览能直接看到 |
| `office check <file.docx\|.xlsx\|.pptx>` | 读回结构：标题、工作表、每页标题、表格、公式数 |
| `office compare old.xlsx new.xlsx` | 对比工作表中保存的数据、公式和可见性 |

不写 `-o` 时输出放在输入文件旁边。写完打印 JSON：`file`（绝对路径）、`bytes` 和 `check`。它从不覆盖输入，`-o` 只能是同类文件，写失败时原来的文件保持不变。退出码：0 成功，1 失败（stderr 一行原因），2 用法错误。Markdown、JSON、CSV 能写什么见 `SKILL.md`。

## 分享前检查 Word 文件

从 Office 1.4 起，可以问“这份文档里还留着批注或者改掉的原文吗？”，也可以运行
`office review report.docx`。程序在本地读取文件，不修改原件。默认报告只列类别、
数量、部件序号和段落位置，不输出文档文字、审阅者姓名、日期、路径或链接目标。

- `tracking` 表示今后编辑时是否开启修订。关闭修订不会删除已有记录。
  只有开关打开时，检查结果不会因此增加一项。
- 插入、删除、移出、移入和属性变化按文件中保存的修订标记计数。
  在 Word 中的一次编辑可能对应多个标记。删除或移出标记之外仍保存的删除文字会单独列出。
- 每条批注按数字编号汇总正文、文中引用和范围标记。请核对没有引用的正文、
  缺少正文的编号、重复引用，以及不完整或重复的范围。没有单独引用的批注也可能是回复。
  程序不判断讨论是否已解决。
- 隐藏文字按直接设置隐藏属性且含文字的文本段计数。同一段有多个隐藏属性只算一次。
  此检查不判断继承的样式或某个阅读器的实际显示效果。

扫描覆盖正文、页眉、页脚、脚注、尾注、批注和设置。即使正文未引用标准部件，
也会检查这些部件。程序还会检查内容类型或正文关系中声明的受支持内部部件。
每个部件的段落按 XML 顺序从 1 开始计数，包含文本框。段落外的记录没有段落编号。

用 `--section comments`、`--section changes` 或 `--section hidden` 筛选列表。
`has_findings` 和汇总数字仍覆盖全部扫描范围。需要查看原文时才加 `--excerpts`。
摘录最多显示 120 个字符，可能包含隐私内容。翻页时将 `next_offset` 传给 `--offset`，
将版本标识传给 `--revision`，保持文件、筛选和摘录选项一致。默认每页 20 条，
可用 `--limit` 指定 1 至 100 条。

沿用原有压缩包和 XML 限制，最多检查 256 个受支持部件、记录 1 万项结果。
检查失败不会输出部分报告。即使未发现问题，分享前仍需单独检查元数据、嵌入文件、
图片、不支持的标记和最终显示效果。

## 对比两份 Excel 文件

从 Office 1.3 起，可以问“新版预算表改了哪些地方？”，也可以运行
`office compare previous.xlsx revised.xlsx`。程序在本地读取两份文件，不重新计算公式，也不打开外部链接。

先看汇总。默认只列工作表名和单元格地址，不输出单元格内容、公式或文件路径。
工作表名也可能涉及隐私。用 `--sheet "年度预算"` 按完整名称指定工作表。
需要核对原文或公式时再加 `--values`。预览最多保留 160 个字符，截短时会标注
`clipped`。对比时仍使用完整内容。

- 工作表改名会显示为删除旧表、新增新表。即使单元格没有变化，也请检查工作表顺序、隐藏状态和工作簿的日期系统。
- 每个变化的地址只计一次。`added` 和 `removed` 表示只在一侧出现的单元格，
  包括新增或删除工作表里的非空单元格。`formula` 表示公式有变，也包括公式与常量互换。
  `cache` 表示公式文本相同，但文件里保存的结果不同。`value` 表示其余数值或类型变化。
- 文本与数字分开判断。`1.00` 和 `1e0` 视为同一个数字。
  只有样式的空单元格、格式、图表、批注和显示方式不参与对比。按坐标比较时，插入一整行可能导致大量地址发生变化。

每页默认列 20 条，可用 `--limit` 指定 1 至 100 条。若结果含 `next_offset`，
将它作为 `--offset`，并用 `--revision` 传入该页的版本标识。文件顺序、工作表选择和是否显示内容保持一致。
汇总覆盖选定范围内的全部变化。替换任一文件后需从第一页重新开始。

每份工作簿沿用 `check` 的压缩包和 XML 限制，另限 10 万个单元格元素、
10 万个共享字符串和 32 MiB 的单元格内容与公式。共享字符串每引用一次就计一次。
遇到共享公式、数组公式、数据表公式、含义不明确的地址或缺失的工作表部件时会停止对比。
命令成功表示对比已完成。查看 `different` 即可知道支持的内容中是否有变化。

## 检查 Excel 隐藏工作表

分享工作簿前可运行 `office check report.xlsx`。从 Office 1.2.0 开始，`sheets` 中的隐藏工作表会标有
`"visibility": "hidden"` 或 `"visibility": "veryHidden"`。两种隐藏方式都会把数据保留在文件里。
深度隐藏的工作表也不会出现在 Excel 的“取消隐藏”对话框中。

检查不会改动工作簿。JSON 报告仍包含工作表名称、首行和已保存的错误摘要，转发报告前也请检查内容。
可见工作表、无法识别的状态和旧版工具都会省略 `visibility`。仅靠这项检查无法判断文件能否安全分享。

## 检查 Excel 文件中已保存的错误

从 Office 扩展 1.1.0 起，`office xlsx` 会在 `check.sheets` 中报告保存的错误。对工作簿运行 `office check`，也能在 `sheets` 里看到相同的信息。假设一张工作表只有 B2 出现除零错误，报告会多出以下字段。

```json
{"error_count": 1, "error_samples": [{"cell": "B2", "code": "#DIV/0!"}]}
```

只统计 Excel 标记为错误且保存了非空结果的单元格，即使它没有公式。每张表按文件顺序最多列出 5 个示例，遇到未知错误码只列地址。普通文本 `#N/A` 不计入。未发现错误的工作表省略这两个字段。

检查不会重新计算公式或修改工作簿。文件保存的结果可能已过时或缺失。命令执行成功也不能保证所有公式都正确。旧版程序和内置命令可能没有这两个字段。

## 大小和平台

每个平台的程序约 4.5 MB。包里有六份（macOS、Linux、Windows，各有 amd64 和 arm64），每台电脑只拿到自己平台的那份，放在 skill 的 `bin/office`。Windows 版是交叉编译的，还没在 Windows 上运行过；如果 Claude Code 匹配不上 Windows 的放行规则，这条命令会和其他命令一样弹审批卡。

## 网络和数据

没有。程序只读给它的文件（以及 Markdown 里写到的图片），只写输出文件，不发任何网络请求：网上的图片不下载，只留说明文字。本包没有密钥、没有设置，也没有 hub 程序（没有 `runtime`），在 hub 上什么都不运行。

## 移植保真

`port.json` 记录了最初移植时的版本。`testdata/parity` 中的样例用于检查与当时 `personad office` 的兼容性。独立扩展还会报告 Excel 文件中已保存的错误。

## 开发

```sh
go -C extensions/office test -race ./...
scripts/package.sh office
```
