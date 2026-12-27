package nodekit

import "strings"

// SettingsArgIndex gives the last settings value and the argument holding it, before any prompt separator.
func SettingsArgIndex(args []string) (string, int) {
	s, index := "", -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--settings" {
			if i+1 < len(args) {
				s, index = args[i+1], i+1
				i++
			}
		} else if v, ok := strings.CutPrefix(a, "--settings="); ok {
			s, index = v, i
		}
	}
	return s, index
}
