package main

import (
	"fmt"
	"strings"
	"testing"
)

const listingBase = "/cloud/remote.php/dav/files/" + testUsername + "/"

func listingXML(items ...string) string {
	return `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns">` + strings.Join(items, "") + `</d:multistatus>`
}

func listingItem(name string, id int, bytes int64, sums ...string) string {
	directory := strings.HasSuffix(name, "/")
	kind, length := `<d:resourcetype/>`, fmt.Sprintf(`<d:getcontentlength>%d</d:getcontentlength>`, bytes)
	missing := ""
	if directory {
		kind = `<d:resourcetype><d:collection/></d:resourcetype>`
		length = ""
		missing = `<d:getcontentlength/>`
	}
	checks := ""
	if len(sums) == 0 {
		missing += `<oc:checksums/>`
	} else {
		checks = `<oc:checksums>`
		for _, s := range sums {
			checks += "<oc:checksum>" + s + "</oc:checksum>"
		}
		checks += `</oc:checksums>`
	}
	if missing != "" {
		missing = `<d:propstat><d:prop>` + missing + `</d:prop><d:status>HTTP/1.1 404 Not Found</d:status></d:propstat>`
	}
	return fmt.Sprintf(`<d:response><d:href>%s</d:href><d:propstat><d:prop>%s%s<d:getetag>&quot;marker%d&quot;</d:getetag><oc:fileid>%d</oc:fileid>%s</d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat>%s</d:response>`, sabreEncodePath(listingBase+name), kind, length, id, id, checks, missing)
}

func listingClient() *client {
	return newClient("https://cloud.example.com/cloud", testUsername, testPassword)
}

func TestReadOneLevelWithOptionalUnavailableChecksumsAndWebRoot(t *testing.T) {
	folder := "Archive 50% & files"
	raw := listingXML(
		listingItem(folder+"/notes/", 2, 0),
		listingItem(folder+"/plain.txt", 3, 0),
		listingItem(folder+"/旅行 100%.txt", 4, 19, "sha256:"+strings.Repeat("A", 64), "MD5:"+strings.Repeat("b", 32), "future:value"),
		listingItem(folder+"/", 1, 0),
	)
	got, err := listingClient().folderListing(folder, []byte(raw))
	if err != nil || len(got) != 4 || got[""].ID != 1 || !got[""].Directory || !got["notes"].Directory || got["plain.txt"].Bytes != 0 ||
		got["plain.txt"].ID != 3 || got["旅行 100%.txt"].Bytes != 19 || got["旅行 100%.txt"].Checksums["SHA256"] != strings.Repeat("a", 64) ||
		len(got["旅行 100%.txt"].Checksums) != 2 {
		t.Fatal(got, err)
	}
}

func TestAmbiguousMultistatusNeverLooksLikeAnAbsentFile(t *testing.T) {
	root := listingItem("Original/", 1, 0)
	file := listingItem("Original/notes", 2, 10)
	sum := listingItem("Original/check", 3, 10, "SHA1:"+strings.Repeat("a", 40))
	for kind, raw := range map[string]string{
		"missing root":          listingXML(file),
		"wrong root":            listingXML(listingItem("Elsewhere/", 1, 0), file),
		"file as root":          listingXML(listingItem("Original", 1, 0)),
		"duplicate root":        listingXML(root, root),
		"duplicate child":       listingXML(root, file, file),
		"same decoded child":    listingXML(root, file, strings.Replace(file, "notes", "%6eotes", 1)),
		"foreign user":          listingXML(root, strings.Replace(file, testUsername+"/", "other/", 1)),
		"foreign root":          listingXML(root, strings.Replace(file, "/cloud/", "/cloud2/", 1)),
		"outside":               listingXML(root, strings.Replace(file, "Original/", "Original2/", 1)),
		"extra level":           listingXML(root, strings.Replace(file, "notes", "child/notes", 1)),
		"encoded delimiter":     listingXML(root, strings.Replace(file, "notes", "child%2fnotes", 1)),
		"relative":              listingXML(root, strings.Replace(file, "notes", "%2e%2e", 1)),
		"second decode":         listingXML(root, strings.Replace(file, "notes", "%252e%252e", 1)),
		"foreign origin":        listingXML(root, strings.Replace(file, "/cloud/", "https://different.example.com/cloud/", 1)),
		"double href":           listingXML(root, strings.Replace(file, "</d:href>", "</d:href><d:href>notes</d:href>", 1)),
		"missing status":        listingXML(root, strings.Replace(file, "<d:status>HTTP/1.1 200 OK</d:status>", "", 1)),
		"forbidden":             listingXML(root, strings.Replace(file, "200 OK", "403 Forbidden", 1)),
		"failed prop":           listingXML(root, strings.Replace(file, "404 Not Found", "500 Error", 1)),
		"failed record":         listingXML(root, `<d:response><d:href>private</d:href><d:status>HTTP/1.1 404 Not Found</d:status></d:response>`),
		"duplicate id property": listingXML(root, strings.Replace(file, "</oc:fileid>", "</oc:fileid><oc:fileid>3</oc:fileid>", 1)),
		"id alias":              listingXML(root, strings.ReplaceAll(file, "oc:fileid", "d:fileid")),
		"invalid id":            listingXML(root, strings.Replace(file, ">2</oc:fileid>", ">0</oc:fileid>", 1)),
		"unknown size":          listingXML(root, strings.Replace(file, "<d:getcontentlength>10</d:getcontentlength>", "", 1)),
		"negative size":         listingXML(root, strings.Replace(file, ">10</d:getcontentlength>", ">-1</d:getcontentlength>", 1)),
		"missing kind":          listingXML(root, strings.Replace(file, "<d:resourcetype/>", "", 1)),
		"missing etag":          listingXML(root, strings.Replace(file, "&quot;marker2&quot;", "", 1)),
		"bad digest":            listingXML(root, strings.Replace(sum, "SHA1:a", "SHA1:x", 1)),
		"duplicate algorithm":   listingXML(root, listingItem("Original/sub", 4, 12, "MD5:"+strings.Repeat("f", 32), "md5:"+strings.Repeat("e", 32))),
		"malformed xml":         listingXML(root, file) + "<d:response/>",
		"directive":             strings.Replace(listingXML(root, file), "?>", "?><!DOCTYPE data>", 1),
		"wrong namespace":       strings.Replace(listingXML(root, file), "DAV:", "other:", 1),
		"non dav response":      listingXML(root, strings.ReplaceAll(file, "d:response", "oc:response")),
	} {
		t.Run(kind, func(t *testing.T) {
			if got, err := listingClient().folderListing("Original", []byte(raw)); err == nil || len(got) != 0 {
				t.Fatal("accepted partial listing", got, err)
			}
		})
	}
}
