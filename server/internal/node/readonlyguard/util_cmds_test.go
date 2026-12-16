package readonlyguard

import "testing"

func TestCheckDateDUSortUniqFalsePositives(t *testing.T) {
	allowNonSecret := func(arg, _ string, _ bool) bool {
		return arg != ".env" && arg != "secret"
	}

	t.Run("date", func(t *testing.T) {
		allowed := [][]string{
			{"-u", "+%Y-%m-%d"},
			{"-j", "-u", "+%s"},
			{"-v-1d", "+%Y-%m-%d"},
			{"-v", "-1s", "+%Y-%m-%d"},
			{"-v-1s", "+%Y-%m-%d"},
			{"-v", "1d", "+%Y-%m-%d"},
			{"-jv-1d", "+%s"},
			{"--date=yesterday", "+%Y-%m-%d"},
			{"-r", "README.md", "+%s"},
		}
		for _, args := range allowed {
			if !SafeDateArgs(args) {
				t.Errorf("SafeDateArgs(%q) = false, want true", args)
			}
			if !CheckDate(args, "/work", allowNonSecret) {
				t.Errorf("CheckDate(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"-v"},
			{"-v", "", "+%s"},
			{"-s", "2026-01-01"},
			{"-js", "2026-01-01"},
			{"--set=2026-01-01"},
			{"202612170000"},
			{"-v-1d", "202612170000"},
			{"-v-1d", "-r", ".env"},
			{"--file", ".env"},
		}
		for _, args := range refused {
			if CheckDate(args, "/work", allowNonSecret) {
				t.Errorf("CheckDate(%q) = true, want false", args)
			}
		}
		for _, args := range [][]string{
			{"-v"},
			{"-s", "2026-01-01"},
			{"-js", "2026-01-01"},
			{"--set=2026-01-01"},
			{"202612170000"},
			{"-v-1d", "202612170000"},
		} {
			if SafeDateArgs(args) {
				t.Errorf("SafeDateArgs(%q) = true, want false", args)
			}
		}
		if CheckDate([]string{"-u"}, "/work", nil) {
			t.Fatal("CheckDate with nil callback must fail closed")
		}
	})

	t.Run("du", func(t *testing.T) {
		allowed := [][]string{
			{"-l", "-sh", "src"},
			{"--count-links", "--time", "src"},
			{"--time=atime", "--time-style=iso", "src"},
			{"--time=mtime", "."},
			{"--time=birth", "src"},
		}
		for _, args := range allowed {
			if !CheckDU(args, "/work", allowNonSecret) {
				t.Errorf("CheckDU(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--count-links=1", "src"},
			{"--time=bogus", "src"},
			{"--time=", "src"},
			{"--files0-from=list.txt"},
			{"--exclude-from", ".env", "src"},
			{"-l", ".env"},
			{"src", "--time"},
		}
		for _, args := range refused {
			if CheckDU(args, "/work", allowNonSecret) {
				t.Errorf("CheckDU(%q) = true, want false", args)
			}
		}
		if CheckDU([]string{"-sh"}, "/work", nil) {
			t.Fatal("CheckDU with nil callback must fail closed")
		}
	})

	t.Run("sort", func(t *testing.T) {
		allowed := [][]string{
			{"--debug", "-n", "a.txt"},
			{"--debug", "--check=quiet", "a.txt"},
			{"-u", "-k", "1,1", "a.txt"},
		}
		for _, args := range allowed {
			if !CheckSort(args, "/work", allowNonSecret) {
				t.Errorf("CheckSort(%q) = false, want true", args)
			}
		}
		refused := [][]string{
			{"--debug=1", "a.txt"},
			{"--debug", "-o", "out.txt", "a.txt"},
			{"--debug", ".env"},
			{"a.txt", "--debug"},
		}
		for _, args := range refused {
			if CheckSort(args, "/work", allowNonSecret) {
				t.Errorf("CheckSort(%q) = true, want false", args)
			}
		}
		if CheckSort([]string{"-n"}, "/work", nil) {
			t.Fatal("CheckSort with nil callback must fail closed")
		}
	})

	t.Run("uniq", func(t *testing.T) {
		if !CheckUniq([]string{"-c", "a.txt"}, "/work", allowNonSecret) {
			t.Fatal("CheckUniq(-c a.txt) = false, want true")
		}
		if CheckUniq([]string{"a.txt", "out.txt"}, "/work", allowNonSecret) {
			t.Fatal("CheckUniq with 2 files must fail closed")
		}
		if CheckUniq([]string{"-c", ".env"}, "/work", allowNonSecret) {
			t.Fatal("CheckUniq with secret file must fail closed")
		}
		if CheckUniq([]string{"-c"}, "/work", nil) {
			t.Fatal("CheckUniq with nil callback must fail closed")
		}
	})
}
