package bookmarks

import "bytes"

func spaceByte(c byte) bool {
	switch c {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	}
	return false
}

// The HTML tokenizer keeps only the first occurrence of each attribute.
// Count href names in the original anchor before Token rewrites its bytes.
// Values, including quoted strings containing "href=", are opaque here.
// The tokenizer remains the only source for the actual decoded URL.
func singleHref(tag []byte) bool {
	end := len(tag) - 1
	if end < 2 || tag[0] != '<' || tag[1] != 'a' && tag[1] != 'A' || tag[end] != '>' {
		return false
	}
	found := false
	for i := 2; i < end; {
		for i < end && (spaceByte(tag[i]) || tag[i] == '/') {
			i++
		}
		if i == end {
			break
		}
		begin := i
		for i < end && !spaceByte(tag[i]) && tag[i] != '/' && tag[i] != '=' {
			i++
		}
		if begin == i {
			return false
		}
		if bytes.EqualFold(tag[begin:i], []byte("href")) {
			if found {
				return false
			}
			found = true
		}
		for i < end && spaceByte(tag[i]) {
			i++
		}
		if i == end || tag[i] != '=' {
			continue
		}
		i++
		for i < end && spaceByte(tag[i]) {
			i++
		}
		if i == end {
			return false
		}
		if tag[i] != '"' && tag[i] != '\'' {
			for i < end && !spaceByte(tag[i]) {
				i++
			}
			continue
		}
		quote := tag[i]
		i++
		for i < end && tag[i] != quote {
			i++
		}
		if i == end {
			return false
		}
		i++
	}
	return found
}
