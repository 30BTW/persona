package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"
)

const (
	maxXMLDepth     = 64
	maxXMLTokens    = 50000
	maxXMLResponses = 500
)

type fileEntry struct {
	Href          string `xml:"href"`
	DisplayName   string `xml:"propstat>prop>displayname"`
	ContentType   string `xml:"propstat>prop>getcontenttype"`
	ContentLength int64  `xml:"propstat>prop>getcontentlength"`
	LastModified  string `xml:"propstat>prop>getlastmodified"`
	ETag          string `xml:"propstat>prop>getetag"`
	FileID        int64  `xml:"propstat>prop>fileid"`
	IsCollection  bool   `xml:"propstat>prop>resourcetype>collection"`
}

type multistatus struct {
	XMLName   xml.Name    `xml:"multistatus"`
	Responses []fileEntry `xml:"response"`
}

type rawMultistatus struct {
	XMLName   xml.Name      `xml:"multistatus"`
	Responses []rawResponse `xml:"response"`
}

type rawResponse struct {
	Href      string        `xml:"href"`
	Status    string        `xml:"status"`
	PropStats []rawPropStat `xml:"propstat"`
}

type rawPropStat struct {
	Prop   rawProp `xml:"prop"`
	Status string  `xml:"status"`
}

type rawResourceType struct {
	Collection *rawCollection `xml:"collection"`
}

type rawCollection struct {
	Value string `xml:",chardata"`
}

type rawProp struct {
	DisplayName   *string          `xml:"displayname"`
	ContentType   *string          `xml:"getcontenttype"`
	ContentLength *string          `xml:"getcontentlength"`
	LastModified  *string          `xml:"getlastmodified"`
	ETag          *string          `xml:"getetag"`
	FileID        *string          `xml:"fileid"`
	ResourceType  *rawResourceType `xml:"resourcetype"`
}

func validateWebDAVXML(data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return errors.New("empty WebDAV XML")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = map[string]string{}
	depth := 0
	tokens := 0
	responses := 0
	sawRoot := false
	rootClosed := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			if !sawRoot || !rootClosed || depth != 0 {
				return errors.New("incomplete WebDAV XML")
			}
			return nil
		}
		if err != nil {
			return err
		}
		tokens++
		if tokens > maxXMLTokens {
			return errors.New("WebDAV XML token limit exceeded")
		}
		switch t := tok.(type) {
		case xml.Directive:
			return errors.New("WebDAV XML directives are not allowed")
		case xml.StartElement:
			if rootClosed {
				return errors.New("trailing WebDAV XML element")
			}
			depth++
			if depth > maxXMLDepth {
				return errors.New("WebDAV XML nesting depth exceeded")
			}
			if !sawRoot {
				if t.Name.Local != "multistatus" || (t.Name.Space != "" && t.Name.Space != "DAV:") {
					return errors.New("unexpected WebDAV root element")
				}
				sawRoot = true
			} else if depth == 2 && t.Name.Local == "response" {
				responses++
				if responses > maxXMLResponses {
					return errors.New("WebDAV XML response count exceeded")
				}
			}
		case xml.EndElement:
			depth--
			if depth < 0 {
				return errors.New("unbalanced WebDAV XML")
			}
			if depth == 0 && sawRoot {
				rootClosed = true
			}
		case xml.CharData:
			if rootClosed && len(bytes.TrimSpace(t)) > 0 {
				return errors.New("trailing WebDAV XML text")
			}
		}
	}
}

func davStatusOK(status string) bool {
	trimmed := strings.TrimSpace(status)
	if trimmed == "" {
		return true
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 || !strings.HasPrefix(strings.ToUpper(fields[0]), "HTTP/") {
		return false
	}
	code, err := strconv.Atoi(fields[1])
	return err == nil && code >= 200 && code < 300
}

func decodeMultistatus(data []byte) (multistatus, error) {
	if err := validateWebDAVXML(data); err != nil {
		return multistatus{}, errors.New("Nextcloud returned invalid WebDAV XML")
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	dec.Entity = map[string]string{}
	var raw rawMultistatus
	if err := dec.Decode(&raw); err != nil {
		return multistatus{}, errors.New("Nextcloud returned invalid WebDAV XML")
	}
	out := multistatus{XMLName: raw.XMLName, Responses: make([]fileEntry, 0, len(raw.Responses))}
	for _, resp := range raw.Responses {
		if resp.Status != "" && !davStatusOK(resp.Status) {
			continue
		}
		entry := fileEntry{Href: resp.Href}
		matchedPropstat := len(resp.PropStats) == 0
		for _, ps := range resp.PropStats {
			if !davStatusOK(ps.Status) {
				continue
			}
			matchedPropstat = true
			p := ps.Prop
			if p.DisplayName != nil && (*p.DisplayName != "" || entry.DisplayName == "") {
				entry.DisplayName = *p.DisplayName
			}
			if p.ContentType != nil && (*p.ContentType != "" || entry.ContentType == "") {
				entry.ContentType = *p.ContentType
			}
			if p.ContentLength != nil {
				if rawLen := strings.TrimSpace(*p.ContentLength); rawLen != "" {
					n, err := strconv.ParseInt(rawLen, 10, 64)
					if err != nil || n < 0 {
						return multistatus{}, errors.New("Nextcloud returned invalid WebDAV XML")
					}
					entry.ContentLength = n
				}
			}
			if p.LastModified != nil && (*p.LastModified != "" || entry.LastModified == "") {
				entry.LastModified = *p.LastModified
			}
			if p.ETag != nil && (*p.ETag != "" || entry.ETag == "") {
				entry.ETag = *p.ETag
			}
			if p.FileID != nil {
				if rawID := strings.TrimSpace(*p.FileID); rawID != "" {
					id, err := strconv.ParseInt(rawID, 10, 64)
					if err != nil || id < 0 {
						return multistatus{}, errors.New("Nextcloud returned invalid WebDAV XML")
					}
					entry.FileID = id
				}
			}
			if p.ResourceType != nil && p.ResourceType.Collection != nil {
				val := strings.TrimSpace(p.ResourceType.Collection.Value)
				if !strings.EqualFold(val, "false") && val != "0" {
					entry.IsCollection = true
				}
			}
		}
		if !matchedPropstat {
			continue
		}
		out.Responses = append(out.Responses, entry)
	}
	return out, nil
}
