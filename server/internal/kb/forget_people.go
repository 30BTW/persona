package kb

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
)

// Profile sources are KB paths (optionally naming a day file), URLs,
// or the user's own word. Only a known surviving raw entity or an
// explicit user source establishes independent lineage.
func purgeProfileSourceKey(source string) string {
	source = strings.TrimPrefix(strings.TrimSpace(source), "./")
	source, _, _ = strings.Cut(source, "#")
	kind, rest, ok := strings.Cut(source, "/")
	if !ok {
		return source
	}
	id, _, _ := strings.Cut(rest, "/")
	if kind == KindDoc || kind == KindMeeting || kind == KindEvent || kind == "moments" {
		id = strings.TrimSuffix(strings.TrimSuffix(id, ".json"), ".md")
	}
	return kind + "/" + id
}

// purgePersonSources rebuilds the person's rendered summary from surviving
// inputs. Keep the old links and profile sources until their dependent text
// and index rows have been replaced, so a partial failure remains retryable.
func (e *Engine) purgePersonSources(pid, source string, chats []string, linked bool, deleted, live map[string]bool, unindex func(string, []string) error) error {
	s := e.Store
	s.personMu.Lock()
	defer s.personMu.Unlock()
	p, ok, err := s.PersonStrict(pid)
	if err != nil || !ok {
		return err
	}
	before := entityMap(p)
	linked = linked || slices.ContainsFunc(chats, func(id string) bool {
		return slices.Contains(p.Chats, id) || slices.Contains(p.Excluded["chats"], id)
	})
	path := s.path(KindPerson, pid, profilesFile)
	fields := map[string]json.RawMessage{}
	if _, err := readRegularJSONStrict(path, &fields); err != nil {
		return err
	}
	profiles := map[string]storedProfile{}
	profileChanged := false
	for writer, raw := range fields {
		if writer == replayMetadataKey {
			continue
		}
		var record storedProfile
		if err := json.Unmarshal(raw, &record); err != nil {
			return err
		}
		previous := record.Profile
		uncertain := writer != UserWriter && (linked || writer == "ext:"+source)
		remove := func(sources []string) bool {
			return uncertain && len(sources) == 0 || slices.ContainsFunc(sources, func(ref string) bool {
				key := purgeProfileSourceKey(ref)
				return deleted[key] || uncertain && key != UserWriter && !live[key]
			})
		}
		p := &record.Profile
		filter := func(items []ProfileItem) []ProfileItem {
			return slices.DeleteFunc(slices.Clone(items), func(item ProfileItem) bool { return remove(item.Sources) })
		}
		p.Facts, p.Views, p.Inferences = filter(p.Facts), filter(p.Views), filter(p.Inferences)
		p.Commitments = slices.DeleteFunc(slices.Clone(p.Commitments), func(item ProfileCommitment) bool { return remove(item.Sources) })
		if !reflect.DeepEqual(previous, *p) {
			profileChanged = true
			if p.Empty() {
				delete(fields, writer)
				continue
			}
			fields[writer], err = json.Marshal(record)
			if err != nil {
				return err
			}
		}
		profiles[writer] = record
	}
	p.Chats = removeStrings(p.Chats, chats)
	taggingInclude(&p.Tagging, "chats", chats...)
	affected := linked || profileChanged
	// Legacy generated fields have no claim-level lineage. Preserve owner
	// locks and independently sourced extension fields; invalidate the rest.
	invalidate := func(field string) bool {
		claim, claimed := p.Provenance[field]
		if !claimed {
			return affected && field != "pinned" && !taggingFieldLocked(&p.Tagging, field)
		}
		uncertain := affected || claim.By == "ext:"+source
		if !(uncertain && len(claim.Evidence) == 0) && !slices.ContainsFunc(claim.Evidence, func(ref Evidence) bool {
			key := KindChat + "/" + ref.Chat
			return deleted[key] || uncertain && !live[key]
		}) {
			return false
		}
		delete(p.Provenance, field)
		p.LockedFields = removeStrings(p.LockedFields, []string{field})
		return true
	}
	for _, field := range []struct {
		name  string
		value *string
	}{{"note", &p.Note}, {"communication_style", &p.CommunicationStyle}, {"importance", &p.Importance}, {"pinned", &p.Pinned}} {
		if invalidate(field.name) {
			*field.value = ""
		}
	}
	if invalidate("relevance") {
		p.Relevance = 0
	}
	if invalidate("tags") {
		p.Tags = []string{}
	}
	for field := range p.Provenance {
		invalidate(field)
	}
	changed := !reflect.DeepEqual(before, entityMap(p))
	if !linked && !changed && !profileChanged {
		return nil
	}
	if unindex != nil {
		if err := unindex(KindPerson, []string{pid}); err != nil {
			return err
		}
	}
	if p.Status == "ignored" {
		if err := removeForgottenFile(s.path(KindPerson, pid, "summary.md")); err != nil {
			return err
		}
	} else if err := s.putSummary(KindPerson, pid, e.renderPersonSummary(p, profiles), true); err != nil {
		return err
	}
	if profileChanged {
		if err := writeJSON(path, fields); err != nil {
			return err
		}
		s.notify(KindPerson, pid, "metadata")
	}
	if changed {
		if err := s.putEntity(KindPerson, pid, p, &p.Tagging, true); err != nil {
			return err
		}
	}
	e.index(KindPerson, pid, p.Name, p.Tagging, p.Note, p.LastSeen)
	return nil
}
