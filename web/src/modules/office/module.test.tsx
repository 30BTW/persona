// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { Blob as NodeBlob } from "node:buffer";
import JSZip from "jszip";
import { expect, it, vi } from "vitest";
import { office } from "./module";
import * as XLSX from "xlsx";
import numbersTemplate from "xlsx/dist/xlsx.zahl";
import { workbookSheets } from "../../lib/sheets";
import { t } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

it("opens a text and photo Word document above 16 MiB and marks omitted media", async () => {
  const zip = new JSZip();
  const rel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships";
  const relationships = (id: string, type: string, target: string) => `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="${id}" Type="${rel}/${type}" Target="${target}"/></Relationships>`;
  zip.file("[Content_Types].xml", '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>');
  zip.file("_rels/.rels", relationships("doc", "officeDocument", "word/document.xml"));
  zip.file("word/_rels/document.xml.rels", relationships("photo", "image", "media/photo.jpg"));
  zip.file("word/document.xml", `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="${rel}" xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"><w:body><w:p><w:r><w:t>Quarterly summary</w:t></w:r><w:r><w:drawing><wp:inline><a:graphic><a:graphicData><pic:pic><pic:blipFill><a:blip r:embed="photo"/></pic:blipFill><pic:spPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="914400" cy="914400"/></a:xfrm></pic:spPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r></w:p><w:sectPr><w:pgSz w:w="12240" w:h="15840"/></w:sectPr></w:body></w:document>`);
  zip.file("word/media/photo.jpg", new Uint8Array(9 << 20));
  zip.file("word/embeddings/attachment.bin", new Uint8Array(12 << 20));
  const data = await zip.generateAsync({ type: "uint8array" });
  const { FilePreview } = await office.load();
  if (!FilePreview) throw new Error("missing file preview");
  const host = document.createElement("div");
  const root = createRoot(host);
  vi.stubGlobal("fetch", () => Promise.resolve(new Response(data as Uint8Array<ArrayBuffer>)));
  vi.stubGlobal("Blob", NodeBlob);
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  try {
    const file = { name: "Review.docx", path: "/Review.docx", size: data.length, stream: true, is_dir: false, truncated: false };
    await act(async () => root.render(<FilePreview mid="demo" file={file} onDownload={() => {}} />));
    await vi.waitFor(async () => {
      await act(async () => {});
      expect(host.querySelector("iframe")?.getAttribute("srcdoc"), host.textContent ?? "").toContain("Quarterly summary");
    });
    expect(host.textContent).toContain(t("office.partial_preview"));
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("opens a two-row Numbers workbook in the interactive grid", async () => {
  const book = XLSX.utils.book_new();
  XLSX.utils.book_append_sheet(book, XLSX.utils.aoa_to_sheet([["Month", "Sales"], ["June", 12]]), "Summary");
  const data = XLSX.write(book, { type: "base64", bookType: "numbers", numbers: numbersTemplate });
  const { FilePreview } = await office.load();
  if (!FilePreview) throw new Error("missing file preview");
  const host = document.createElement("div");
  const root = createRoot(host);
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  const parsed = vi.fn();
  vi.stubGlobal("Worker", class {
    onmessage!: (event: { data: { sheets: ReturnType<typeof workbookSheets> } }) => void;
    postMessage({ bytes }: { bytes: ArrayBuffer }) {
      this.onmessage({ data: { sheets: workbookSheets(XLSX, XLSX.read(new Uint8Array(bytes), { type: "array", dense: true })) } });
      parsed();
    }
    terminate() {}
  });
  try {
    const file = { name: "Sales.numbers", path: "/Sales.numbers", size: atob(data).length, data, is_dir: false, truncated: false };
    await act(async () => root.render(<FilePreview mid="demo" file={file} onDownload={() => {}} />));
    await act(async () => { await vi.waitFor(() => expect(parsed).toHaveBeenCalledOnce()); });
    const grid = host.querySelector('[role="grid"]');
    expect(grid?.textContent).toContain("June");
    expect(grid?.textContent).toContain("12");
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("opens the embedded Numbers preview without starting a workbook parser", async () => {
  const zip = new JSZip();
  zip.file("QuickLook/Preview.pdf", "%PDF-1.4");
  const data = await zip.generateAsync({ type: "base64" });
  const { FilePreview } = await office.load();
  if (!FilePreview) throw new Error("missing file preview");
  const host = document.createElement("div");
  const root = createRoot(host);
  const worker = vi.fn();
  vi.stubGlobal("Worker", worker);
  const create = vi.fn(() => "blob:numbers-preview");
  const revoke = vi.fn();
  vi.stubGlobal("URL", class extends URL { static createObjectURL = create; static revokeObjectURL = revoke; });
  try {
    const file = { name: "Budget.numbers", path: "/Budget.numbers", size: atob(data).length, data, is_dir: false, truncated: false };
    await act(async () => root.render(<FilePreview mid="demo" file={file} onDownload={() => {}} />));
    expect(host.querySelector("iframe")?.getAttribute("src")).toBe("blob:numbers-preview");
    expect(create).toHaveBeenCalledOnce();
    expect(worker).not.toHaveBeenCalled();
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
  expect(revoke).toHaveBeenCalledWith("blob:numbers-preview");
});

it("checks repeated header images before serializing a Word preview", async () => {
  const { checkDocxDomBudget } = await import("./OfficeView");
  const body = document.createElement("section");
  const header = document.createElement("img");
  header.setAttribute("src", "data:image/png;base64,iVBORw0KGgo=");
  body.append(header);
  expect(() => checkDocxDomBudget([body], 64)).not.toThrow();
  body.append(header.cloneNode());
  expect(() => checkDocxDomBudget([body], 64)).toThrow();
});

it("tameLinks keeps canonical credential-free http(s) URLs and strips unsafe or userinfo links", async () => {
  const { tameLinks } = await import("./OfficeView");
  const root = document.createElement("div");
  root.innerHTML =
    '<a id="ok" href="https://example.com/doc?x=1">ok</a>' +
    '<a id="cred" href="https://user:pass@evil.example/doc">cred</a>' +
    '<a id="bs" href="https://evil.example\\@trusted.example/doc">bs</a>' +
    '<a id="js" href="javascript:alert(1)" target="_top" rel="opener">js</a>';
  tameLinks(root);
  const ok = root.querySelector("#ok")!;
  expect(ok.getAttribute("href")).toBe("https://example.com/doc?x=1");
  expect(ok.getAttribute("target")).toBe("_blank");
  expect(ok.getAttribute("rel")).toBe("noopener noreferrer");
  for (const id of ["#cred", "#bs", "#js"]) {
    const el = root.querySelector(id)!;
    expect(el.hasAttribute("href"), id).toBe(false);
    expect(el.hasAttribute("target"), id).toBe(false);
    expect(el.hasAttribute("rel"), id).toBe(false);
  }
});
