package mail

import (
	"bytes"
	"net"
	"runtime"
	"strings"
	"sync"
	"weak"

	"github.com/emersion/go-imap/v2/imapclient"
)

// searchResponseObserver associates complete SEARCH/ESEARCH response frames
// with the UID SEARCH command that issued them. go-imap cannot distinguish a
// missing SEARCH response from an explicit empty one, and a connection-level
// count can attribute a wrong-tag ESEARCH or a pre-read response after a
// tagged OK to the wrong command, so frames are tracked per command tag.
type searchResponseObserver struct {
	mu           sync.Mutex
	active       map[string]*searchCommandRecord
	order        []string
	completedSeq uint64
	lastResult   searchCommandResult
}

type searchCommandRecord struct {
	sawSearch  bool
	sawESearch bool
}

type searchCommandResult struct {
	hasSearchData bool
}

var searchObserverConns sync.Map // map[weak.Pointer[imapclient.Client]]*searchResponseObserver

func registerSearchObserver(c *imapclient.Client, obs *searchResponseObserver) {
	if c == nil || obs == nil {
		return
	}
	key := weak.Make(c)
	searchObserverConns.Store(key, obs)
	runtime.AddCleanup(c, func(k weak.Pointer[imapclient.Client]) {
		searchObserverConns.Delete(k)
	}, key)
}

func searchObserverFor(c *imapclient.Client) *searchResponseObserver {
	if c == nil {
		return nil
	}
	v, ok := searchObserverConns.Load(weak.Make(c))
	if !ok {
		return nil
	}
	obs, _ := v.(*searchResponseObserver)
	return obs
}

func (o *searchResponseObserver) registerSearch(tag string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.active == nil {
		o.active = make(map[string]*searchCommandRecord)
	}
	if _, exists := o.active[tag]; exists {
		return
	}
	o.active[tag] = &searchCommandRecord{}
	o.order = append(o.order, tag)
}

func (o *searchResponseObserver) firstActiveSearchTagLocked() string {
	for _, tag := range o.order {
		if _, ok := o.active[tag]; ok {
			return tag
		}
	}
	return ""
}

func (o *searchResponseObserver) completedSnapshot() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.completedSeq
}

func (o *searchResponseObserver) resultAfter(seq uint64) (searchCommandResult, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.completedSeq == seq {
		return searchCommandResult{}, false
	}
	return o.lastResult, true
}

func (o *searchResponseObserver) onServerFrame(frameType string, prefix []byte) {
	switch frameType {
	case "SEARCH":
		o.mu.Lock()
		if tag := o.firstActiveSearchTagLocked(); tag != "" {
			o.active[tag].sawSearch = true
		}
		o.mu.Unlock()
	case "ESEARCH":
		tag, hasTag := esearchCorrelatorTag(prefix)
		o.mu.Lock()
		if hasTag {
			if rec, ok := o.active[tag]; ok {
				rec.sawESearch = true
			}
		} else if tag := o.firstActiveSearchTagLocked(); tag != "" {
			o.active[tag].sawESearch = true
		}
		o.mu.Unlock()
	case "TAGGED":
		tag, _, ok := parseTaggedFrame(prefix)
		if !ok {
			return
		}
		o.mu.Lock()
		if rec, exists := o.active[tag]; exists {
			delete(o.active, tag)
			for i, ordered := range o.order {
				if ordered == tag {
					o.order = append(o.order[:i], o.order[i+1:]...)
					break
				}
			}
			o.completedSeq++
			o.lastResult = searchCommandResult{hasSearchData: rec.sawSearch || rec.sawESearch}
		}
		o.mu.Unlock()
	}
}

func (o *searchResponseObserver) wrap(conn net.Conn) net.Conn {
	c := &searchObserverConn{Conn: conn, obs: o}
	c.client = clientFrameParser{obs: o}
	c.server = serverFrameParser{obs: o}
	return c
}

type searchObserverConn struct {
	net.Conn
	obs *searchResponseObserver

	writeMu sync.Mutex
	client  clientFrameParser
	server  serverFrameParser
}

func (c *searchObserverConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.server.feed(p[:n])
	}
	return n, err
}

func (c *searchObserverConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	c.client.feed(p)
	c.writeMu.Unlock()
	return c.Conn.Write(p)
}

func (c *searchObserverConn) observeClient(p []byte) { c.client.feed(p) }
func (c *searchObserverConn) observeServer(p []byte) { c.server.feed(p) }

type clientFrameParser struct {
	obs              *searchResponseObserver
	line             []byte
	literalRemaining int64
}

func (p *clientFrameParser) feed(data []byte) {
	for len(data) > 0 {
		if p.literalRemaining > 0 {
			if int64(len(data)) <= p.literalRemaining {
				p.literalRemaining -= int64(len(data))
				return
			}
			data = data[p.literalRemaining:]
			p.literalRemaining = 0
			continue
		}
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			if len(p.line) < maxStartTLSLineBytes {
				p.line = append(p.line, data...)
			}
			return
		}
		if len(p.line) < maxStartTLSLineBytes {
			p.line = append(p.line, data[:idx]...)
		}
		p.finishLine()
		p.line = p.line[:0]
		data = data[idx+1:]
	}
}

func (p *clientFrameParser) finishLine() {
	body := bytes.TrimSuffix(p.line, []byte("\r"))
	fields := strings.Fields(string(body))
	if len(fields) >= 3 && strings.EqualFold(fields[1], "UID") && strings.EqualFold(fields[2], "SEARCH") {
		p.obs.registerSearch(fields[0])
	}
	if size, ok := literalSizeAtLineEnd(body); ok {
		p.literalRemaining = size
	}
}

type serverFrameParser struct {
	obs *searchResponseObserver

	literalRemaining int64
	inFrame          bool
	framePrefix      []byte
	frameType        string
	segPrefix        [128]byte
	segPrefixLen     int
	segTail          [32]byte
	segTailLen       int
}

func (p *serverFrameParser) resetSegment() {
	p.segPrefixLen, p.segTailLen = 0, 0
}

func (p *serverFrameParser) feed(data []byte) {
	for len(data) > 0 {
		if p.literalRemaining > 0 {
			if int64(len(data)) <= p.literalRemaining {
				p.literalRemaining -= int64(len(data))
				if p.literalRemaining == 0 {
					p.inFrame = true
					p.resetSegment()
				}
				return
			}
			data = data[p.literalRemaining:]
			p.literalRemaining = 0
			p.inFrame = true
			p.resetSegment()
			continue
		}
		idx := bytes.IndexByte(data, '\n')
		if idx < 0 {
			p.feedSegment(data)
			return
		}
		segment := data[:idx]
		if len(segment) > 0 && segment[len(segment)-1] == '\r' {
			segment = segment[:len(segment)-1]
		}
		if len(segment) > 0 {
			p.feedSegment(segment)
		} else if p.segTailLen > 0 && p.segTail[p.segTailLen-1] == '\r' {
			p.segTailLen--
			if p.segPrefixLen > 0 && p.segPrefix[p.segPrefixLen-1] == '\r' {
				p.segPrefixLen--
			}
		}
		p.finishSegment()
		data = data[idx+1:]
	}
}

func (p *serverFrameParser) feedSegment(segment []byte) {
	if len(segment) == 0 {
		return
	}
	if !p.inFrame && p.segPrefixLen < len(p.segPrefix) {
		n := min(len(segment), len(p.segPrefix)-p.segPrefixLen)
		copy(p.segPrefix[p.segPrefixLen:], segment[:n])
		p.segPrefixLen += n
	}
	if len(segment) >= len(p.segTail) {
		copy(p.segTail[:], segment[len(segment)-len(p.segTail):])
		p.segTailLen = len(p.segTail)
		return
	}
	if p.segTailLen+len(segment) > len(p.segTail) {
		drop := p.segTailLen + len(segment) - len(p.segTail)
		copy(p.segTail[:], p.segTail[drop:p.segTailLen])
		p.segTailLen -= drop
	}
	copy(p.segTail[p.segTailLen:], segment)
	p.segTailLen += len(segment)
}

func (p *serverFrameParser) finishSegment() {
	if !p.inFrame {
		p.framePrefix = append(p.framePrefix[:0], p.segPrefix[:p.segPrefixLen]...)
		p.frameType, _, _ = serverFrameInfo(p.framePrefix)
	}
	if serverFrameTakesLiterals(p.frameType) {
		if size, ok := literalSizeAtLineEnd(p.segTail[:p.segTailLen]); ok {
			p.literalRemaining = size
			p.inFrame = true
			p.resetSegment()
			return
		}
	}
	p.obs.onServerFrame(p.frameType, p.framePrefix)
	p.inFrame = false
	p.framePrefix = p.framePrefix[:0]
	p.frameType = ""
	p.resetSegment()
}

func serverFrameInfo(prefix []byte) (frameType, tag, status string) {
	s := string(prefix)
	if strings.HasPrefix(s, "* ") {
		first, after := cutAtom(s[2:])
		if first == "" {
			return "", "", ""
		}
		if isASCIIUint(first) {
			second, _ := cutAtom(after)
			if second == "" {
				return "UNTAGGED", "", ""
			}
			return strings.ToUpper(second), "", ""
		}
		return strings.ToUpper(first), "", ""
	}
	if strings.HasPrefix(s, "+ ") || s == "+" {
		return "CONTINUE", "", ""
	}
	first, after := cutAtom(s)
	if first == "" {
		return "", "", ""
	}
	second, _ := cutAtom(after)
	return "TAGGED", first, strings.ToUpper(second)
}

func cutAtom(s string) (atom, rest string) {
	if i := strings.IndexByte(s, ' '); i >= 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

func isASCIIUint(s string) bool {
	if s == "" {
		return false
	}
	for _, b := range s {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

func serverFrameTakesLiterals(frameType string) bool {
	switch frameType {
	case "FETCH", "LIST", "LSUB", "XLIST", "STATUS", "ID", "METADATA", "GETMETADATA":
		return true
	}
	return false
}

func parseTaggedFrame(prefix []byte) (tag, status string, ok bool) {
	fields := strings.Fields(string(prefix))
	if len(fields) < 2 || fields[0] == "*" || fields[0] == "+" {
		return "", "", false
	}
	return fields[0], strings.ToUpper(fields[1]), true
}

func esearchCorrelatorTag(prefix []byte) (string, bool) {
	s := string(prefix)
	if len(s) < len("* ESEARCH") || !strings.EqualFold(s[:len("* ESEARCH")], "* ESEARCH") {
		return "", false
	}
	rest := s[len("* ESEARCH"):]
	if len(rest) == 0 || rest[0] != ' ' {
		return "", false
	}
	rest = strings.TrimLeft(rest[1:], " ")
	if !strings.HasPrefix(rest, "(") {
		return "", false
	}
	end := strings.IndexByte(rest, ')')
	if end < 0 {
		return "", false
	}
	fields := strings.Fields(rest[1:end])
	if len(fields) < 2 || !strings.EqualFold(fields[0], "TAG") {
		return "", false
	}
	return strings.Trim(fields[1], "\""), true
}

func literalSizeAtLineEnd(tail []byte) (int64, bool) {
	if len(tail) == 0 || tail[len(tail)-1] != '}' {
		return 0, false
	}
	end := len(tail) - 1
	if end > 0 && tail[end-1] == '+' {
		end--
	}
	start := end
	for start > 0 && tail[start-1] >= '0' && tail[start-1] <= '9' {
		start--
	}
	if start == end || start == 0 || tail[start-1] != '{' {
		return 0, false
	}
	if start > 1 && tail[start-2] != ' ' && tail[start-2] != '(' {
		return 0, false
	}
	var size int64
	for _, b := range tail[start:end] {
		d := int64(b - '0')
		if size > (1<<63-1-d)/10 {
			return 0, false
		}
		size = size*10 + d
	}
	return size, true
}
