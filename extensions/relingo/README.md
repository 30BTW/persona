# Relingo

A reading page with two modes: translation keeps the article and adds a translation under each block, and vocabulary underlines candidate words so they can be opened and remembered. Paste your own English passage (up to 8000 characters) to read it in either mode, and restore the built-in sample article at any time. The same saved words are available to the app through the `text_lookup` contribution: tap an English word anywhere in Persona to see its meaning and save it.

The saved list is a small vocabulary manager: filter by all, learning or mastered, search by word or meaning, open any saved word to mark it mastered or remove it, and show a CSV list to copy into Anki, Excel or Notion.

Relingo runs on its own. The dictionary is built into the program, and nothing needs to be installed or run on the command line.

This extension was `termwise` through version 0.1.2. Version 0.2.0 is `relingo` and declares that predecessor on the market entry, so an installed copy keeps its settings and data directory. Version 0.3.0 adds custom passage reading, vocabulary management and CSV export. Saved words stay in `reading.json`.

- [Guide](../../docs/extensions/relingo.md)
- [Manifest](persona-extension.json)
- [Development and tests](../../docs/development.md)

Word glosses are a subset of ECDICT, and the candidate rules and developer word list were adapted from [s546126/termwise](https://github.com/s546126/termwise) and are bundled here. See [NOTICE.md](NOTICE.md).

Relingo is also the name of an existing commercial English-vocabulary product. This extension is not that product and is not affiliated with it.
