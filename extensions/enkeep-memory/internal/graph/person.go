package graph

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

var technicalPersonLabel = regexp.MustCompile(`(?i)(^|[^[:alnum:]])(?:cluster|pipeline|database|namespace|handshake|deployment)([^[:alnum:]]|$)|集群|流水线|数据库|命名空间|故障排查|任务标题`)
var personTaskTitle = regexp.MustCompile(`(?i)^(?:fix|review|triage|investigate|implement|deploy|update|migrate)\s+\S+\s+\S`)

func validPersonName(name string) bool {
	name = CanonicalName(name, "person")
	return name != "" && !isGeneric(name) && !entry.IsGenericPersonName(name) &&
		!entry.IsAutomatedPerson("", name) && !SessionLike(name) &&
		!strings.ContainsAny(name, "@/\\:[]") && strings.IndexFunc(name, unicode.IsLetter) >= 0 &&
		utf8.RuneCountInString(name) <= 48 && len(strings.Fields(name)) <= 7 &&
		!technicalPersonLabel.MatchString(name) && !personTaskTitle.MatchString(name)
}

func validPersonNode(n *store.Node) bool {
	if n.Type != "person" || n.ID == Me {
		return true
	}
	if !validPersonName(n.Name) || slices.ContainsFunc(n.Refs, entry.IsAutomatedAccount) {
		return false
	}
	typ, _ := MisfiledPersonType(n.Name)
	return typ == "" || slices.ContainsFunc(n.Refs, func(ref string) bool { return accountID(ref) != "" })
}

// ExcludeInvalidPeople retires legacy non-person labels from the live graph.
// The nodes and their source evidence remain in storage.
func (b *Builder) ExcludeInvalidPeople() int {
	excluded := 0
	for _, n := range b.G.Nodes {
		if isLiveNode(n) && !validPersonNode(n) {
			n.Status = "not_entity"
			excluded++
		}
	}
	if excluded > 0 {
		b.G.BumpRev()
	}
	return excluded
}

func accountID(ref string) string {
	id, _ := strings.CutPrefix(ref, "people/")
	return id
}

// personAccounts includes the references on merged children. Otherwise an
// unreferenced root can be used to merge distinct accounts transitively.
func personAccounts(g *store.Graph) map[string][]string {
	accounts := make(map[string][]string)
	for id, n := range g.Nodes {
		if n == nil || n.Type != "person" || len(n.Refs) == 0 {
			continue
		}
		root := g.Resolve(id)
		for _, ref := range n.Refs {
			if account := accountID(ref); account != "" && !slices.Contains(accounts[root], account) {
				accounts[root] = append(accounts[root], account)
			}
		}
	}
	return accounts
}

func (b *Builder) accounts() map[string][]string {
	if b.personAccountRefs == nil {
		b.personAccountRefs = personAccounts(b.G)
	}
	return b.personAccountRefs
}

func distinctPersonAccounts(a, b []string) bool {
	return len(a) != 0 && len(b) != 0 && (len(a) != 1 || len(b) != 1 || a[0] != b[0])
}

func (b *Builder) confirmedPersonMerge(a, other []string) bool {
	for _, merge := range b.confirmedPeople {
		contains := func(id string) bool { return slices.Contains(merge.Persons, "person:"+id) }
		if !slices.ContainsFunc(a, func(id string) bool { return !contains(id) }) &&
			!slices.ContainsFunc(other, func(id string) bool { return !contains(id) }) {
			return true
		}
	}
	return false
}
