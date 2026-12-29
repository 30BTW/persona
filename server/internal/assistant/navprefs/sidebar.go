package navprefs

import (
	"fmt"
	"slices"
)

func checkSidebarOmitted(keys []string) error {
	if len(keys) > PagesMost {
		return fmt.Errorf("sidebar_omitted: at most %d pages", PagesMost)
	}
	for _, key := range keys {
		if !canOmitPage(key) {
			return fmt.Errorf("sidebar_omitted: cannot omit %q", key)
		}
	}
	return nil
}

func canOmitPage(key string) bool {
	return key != "" && ValidStartPage(key)
}

func checkSidebarEnabled(keys []string) error {
	if len(keys) > PagesMost {
		return fmt.Errorf("sidebar_enabled: at most %d pages", PagesMost)
	}
	for _, key := range keys {
		if !canOmitPage(key) {
			return fmt.Errorf("sidebar_enabled: invalid page %q", key)
		}
	}
	return nil
}

func ProjectSidebarOmitted(keys []string) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		key = sidebarPageKey(key)
		if canOmitPage(key) && !seen[key] {
			out = append(out, key)
			seen[key] = true
		}
	}
	return out
}

func ProjectSidebarEnabled(keys []string) []string {
	return ProjectSidebarOmitted(keys)
}

func EditSidebarOmitted(stored []string, op, page string) ([]string, error) {
	page = sidebarPageKey(page)
	if !canOmitPage(page) {
		return nil, fmt.Errorf("sidebar_omitted: cannot omit %q", page)
	}
	keys := ProjectSidebarOmitted(stored)
	index := slices.Index(keys, page)
	switch op {
	case "omit_page":
		if index < 0 {
			keys = append(keys, page)
		}
	case "restore_page":
		if index >= 0 {
			keys = slices.Delete(keys, index, index+1)
		}
		if keys == nil {
			keys = []string{}
		}
	default:
		return nil, fmt.Errorf("unknown sidebar operation %q", op)
	}
	return keys, checkSidebarOmitted(keys)
}

func EditSidebarEnabled(stored []string, op, page string) ([]string, error) {
	page = sidebarPageKey(page)
	if !canOmitPage(page) {
		return nil, fmt.Errorf("sidebar_enabled: invalid page %q", page)
	}
	keys := ProjectSidebarEnabled(stored)
	index := slices.Index(keys, page)
	switch op {
	case "enable_page":
		if index < 0 {
			keys = append(keys, page)
		}
	case "disable_page":
		if index >= 0 {
			keys = slices.Delete(keys, index, index+1)
		}
		if keys == nil {
			keys = []string{}
		}
	default:
		return nil, fmt.Errorf("unknown sidebar operation %q", op)
	}
	return keys, checkSidebarEnabled(keys)
}

// ShowPages updates the stored arrangement for a shortcut announced by the
// assistant. Only its placement changes. Visibility remains the owner's choice.
func (r *Record) ShowPages(keys []string) (bool, error) {
	pages := Pages{Order: []string{}, Shown: []string{}, Hidden: []string{}}
	if r.Pages != nil {
		pages = *r.Pages
	}
	shown := slices.Clone(pages.Shown)
	for _, k := range keys {
		if !slices.Contains(shown, k) {
			shown = append(shown, k)
		}
	}
	hidden := slices.DeleteFunc(slices.Clone(pages.Hidden), func(k string) bool { return slices.Contains(keys, k) })
	if len(shown) == len(pages.Shown) && len(hidden) == len(pages.Hidden) {
		return false, nil
	}
	pages.Shown, pages.Hidden = shown, hidden
	if pages.Order == nil {
		pages.Order = []string{}
	}
	if pages.Hidden == nil {
		pages.Hidden = []string{}
	}
	if err := pages.Check(); err != nil {
		return false, err
	}
	r.Pages = &pages
	return true, nil
}
