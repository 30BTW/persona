package main

import (
	"bytes"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/url"
	"strconv"
	"strings"
)

const (
	davNamespace     = "DAV:"
	cloudNamespace   = "http://owncloud.org/ns"
	folderProperties = `<?xml version="1.0" encoding="UTF-8"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><d:resourcetype/><d:getetag/><d:getcontentlength/><oc:fileid/><oc:checksums/></d:prop></d:propfind>`
)

// A search may skip a failed result. A folder comparison cannot, since
// dropping one response would incorrectly mark its counterpart missing.
// Keep property namespaces, statuses and duplicates visible until checked.
type folderXML struct {
	XMLName  xml.Name
	Text     string      `xml:",chardata"`
	Children []folderXML `xml:",any"`
}

func (x folderXML) named(ns, local string) bool {
	return x.XMLName.Space == ns && x.XMLName.Local == local
}

func (x folderXML) leaf() bool  { return len(x.Children) == 0 }
func (x folderXML) clean() bool { return strings.TrimSpace(x.Text) == "" }

func parseStoredSums(x folderXML) (map[string]string, error) {
	if !x.clean() || len(x.Children) > 16 {
		return nil, errFolderListing
	}
	sizes := map[string]int{"MD5": 32, "SHA1": 40, "SHA256": 64, "SHA3-256": 64, "ADLER32": 8}
	sums := map[string]string{}
	for _, field := range x.Children {
		if !field.named(cloudNamespace, "checksum") || !field.leaf() || len(field.Text) > 192 {
			return nil, errFolderListing
		}
		name, digest, ok := strings.Cut(strings.TrimSpace(field.Text), ":")
		if !ok || name == "" || digest == "" {
			return nil, errFolderListing
		}
		name = strings.ToUpper(name)
		size, known := sizes[name]
		if !known {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil || len(digest) != size || sums[name] != "" {
			return nil, errFolderListing
		}
		sums[name] = strings.ToLower(digest)
	}
	return sums, nil
}

type folderProps struct {
	item         folderEntry
	seen         map[xml.Name]bool
	kind, length bool
}

func (p *folderProps) add(field folderXML, ok bool) error {
	if p.seen[field.XMLName] {
		return errFolderListing
	}
	p.seen[field.XMLName] = true
	if !ok {
		// A folder commonly has no content length. The optional checksum
		// property can be unavailable even on an ordinary readable file.
		if !field.leaf() || !field.clean() || !field.named(davNamespace, "getcontentlength") && !field.named(cloudNamespace, "checksums") {
			return errFolderListing
		}
		return nil
	}
	text := strings.TrimSpace(field.Text)
	switch {
	case field.named(davNamespace, "resourcetype"):
		if !field.clean() || len(field.Children) > 1 {
			return errFolderListing
		}
		if len(field.Children) == 1 {
			marker := field.Children[0]
			if !marker.named(davNamespace, "collection") || !marker.leaf() || !marker.clean() {
				return errFolderListing
			}
			p.item.Directory = true
		}
		p.kind = true
	case field.named(davNamespace, "getetag"):
		if !field.leaf() || text == "" || len(text) > 512 {
			return errFolderListing
		}
		p.item.ETag = text
	case field.named(davNamespace, "getcontentlength"):
		if !field.leaf() {
			return errFolderListing
		}
		if text != "" {
			n, err := strconv.ParseUint(text, 10, 63)
			if err != nil {
				return errFolderListing
			}
			p.item.Bytes = int64(n)
			p.length = true
		}
	case field.named(cloudNamespace, "fileid"):
		id, err := strconv.ParseUint(text, 10, 63)
		if !field.leaf() || err != nil || id == 0 {
			return errFolderListing
		}
		p.item.ID = int64(id)
	case field.named(cloudNamespace, "checksums"):
		sums, err := parseStoredSums(field)
		if err != nil {
			return err
		}
		p.item.Checksums = sums
	default:
		return errFolderListing
	}
	return nil
}

func (p *folderProps) status(x folderXML) error {
	if !x.clean() || len(x.Children) != 2 {
		return errFolderListing
	}
	prop, status := x.Children[0], x.Children[1]
	if status.named(davNamespace, "prop") {
		prop, status = status, prop
	}
	if !prop.named(davNamespace, "prop") || !prop.clean() || len(prop.Children) == 0 ||
		!status.named(davNamespace, "status") || !status.leaf() {
		return errFolderListing
	}
	fields := strings.Fields(status.Text)
	if len(fields) < 2 || (fields[0] != "HTTP/1.1" && fields[0] != "HTTP/1.0" && fields[0] != "HTTP/2" && fields[0] != "HTTP/2.0") ||
		(fields[1] != "200" && fields[1] != "404") {
		return errFolderListing
	}
	for _, field := range prop.Children {
		if err := p.add(field, fields[1] == "200"); err != nil {
			return err
		}
	}
	return nil
}

func parseFolderResponse(x folderXML) (string, folderEntry, error) {
	var none folderEntry
	var href string
	props := folderProps{seen: map[xml.Name]bool{}}
	if !x.clean() {
		return "", none, errFolderListing
	}
	for _, part := range x.Children {
		switch {
		case part.named(davNamespace, "href"):
			if !part.leaf() || href != "" || part.Text == "" || len(part.Text) > 8192 {
				return "", none, errFolderListing
			}
			href = part.Text
		case part.named(davNamespace, "propstat"):
			if err := props.status(part); err != nil {
				return "", none, err
			}
		default:
			return "", none, errFolderListing
		}
	}
	item := props.item
	if !props.kind || href == "" || item.ID == 0 || item.ETag == "" || !item.Directory && !props.length {
		return "", none, errFolderListing
	}
	if item.Directory {
		item.Bytes = 0
	}
	return href, item, nil
}

// Decode a single time, then require the exact configured prefix and one
// direct child. Never follow an href, alternate host or redirect.
func (c *client) folderChild(folder, href string, directory bool) (string, error) {
	if hasRawHrefSmuggling(href) {
		return "", errFolderListing
	}
	path, err := url.PathUnescape(href)
	if err != nil {
		return "", errFolderListing
	}
	name, ok := strings.CutPrefix(path, c.webroot()+"/remote.php/dav/files/"+c.username+"/")
	if !ok {
		return "", errFolderListing
	}
	if directory {
		name = strings.TrimSuffix(name, "/")
	}
	if !validRemotePath(name) {
		return "", errFolderListing
	}
	if name == folder && directory {
		return "", nil
	}
	child, ok := strings.CutPrefix(name, folder+"/")
	if !ok || strings.Contains(child, "/") {
		return "", errFolderListing
	}
	return child, nil
}

func (c *client) folderListing(folder string, raw []byte) (map[string]folderEntry, error) {
	if validateWebDAVXML(raw) != nil {
		return nil, errFolderListing
	}
	result := map[string]folderEntry{}
	d := xml.NewDecoder(bytes.NewReader(raw))
	root := false
	for {
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errFolderListing
		}
		switch t := token.(type) {
		case xml.StartElement:
			if !root {
				if t.Name.Space != davNamespace || t.Name.Local != "multistatus" {
					return nil, errFolderListing
				}
				root = true
				continue
			}
			if t.Name.Space != davNamespace || t.Name.Local != "response" {
				return nil, errFolderListing
			}
			var x folderXML
			if d.DecodeElement(&x, &t) != nil {
				return nil, errFolderListing
			}
			href, item, err := parseFolderResponse(x)
			if err != nil {
				return nil, err
			}
			child, err := c.folderChild(folder, href, item.Directory)
			if err != nil {
				return nil, err
			}
			if _, ok := result[child]; ok {
				return nil, errFolderListing
			}
			result[child] = item
		case xml.CharData:
			if len(bytes.TrimSpace(t)) != 0 {
				return nil, errFolderListing
			}
		}
	}
	if !result[""].Directory {
		return nil, errFolderListing
	}
	return result, nil
}
