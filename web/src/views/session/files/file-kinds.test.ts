import { describe, expect, it } from "vitest";
import { fileIcon } from "./file-kinds";

describe("fileIcon", () => {
  it("gives a listing's file the icon of its family", () => {
    const families: Record<string, string[]> = {
      image: ["icon.png", "photo.HEIC", "logo.svg"],
      book: ["README.md", "notes.txt", "Report.docx", "deck.pptx", "old.rtf"],
      braces: ["config.yaml", "data.json", "Cargo.lock"],
      sheet: ["export.csv", "Budget.xlsx", "table.numbers"],
      file: ["paper.pdf", "build-log.zip", "App.dmg", "song.mp3", "clip.mp4", "Inter.woff2", "Makefile", ".env", ""],
      code: ["Package.swift", "app.py", "build.sh", "seed.sql", "index.html", "analysis.ipynb"],
    };
    for (const [icon, names] of Object.entries(families)) for (const name of names) expect(fileIcon(name), name).toBe(icon);
  });

  it("tells the common languages, Markdown, shell and SQL apart before a link's words", () => {
    expect(["app.py", "main.go", "app.ts", "app.JSX"].map((name) => fileIcon(name, true))).toEqual(["file-code", "file-code", "file-code", "file-code"]);
    expect(["README.md", "run.sh", "seed.sql"].map((name) => fileIcon(name, true))).toEqual(["file-text", "terminal", "database"]);
    expect(["Package.swift", "notes.txt", "clip.mp4", "Makefile"].map((name) => fileIcon(name, true))).toEqual(["code", "book", "file", "file"]);
  });
});
