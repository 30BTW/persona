package codexstart

import "testing"

func TestChoosesProvider(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"codex", "-c", "model_provider=custom"}, true},
		{[]string{"codex", "--config=model_provider=custom"}, true},
		{[]string{"codex", "--config=model_provider=custom", "exec", "hi"}, true},
		{[]string{"codex", "--config=model_provider=custom", "--json"}, true},
		{[]string{"codex", "-cmodel_provider=custom"}, true},
		{[]string{"codex", "-c", "profile=work"}, true},
		{[]string{"codex", "-c=model_provider=custom"}, true},
		{[]string{"codex", "-p", "work"}, true},
		{[]string{"codex", "--profile", "work"}, true},
		{[]string{"codex", "--oss"}, true},
		{[]string{"codex", "-c", "model=gpt-x"}, false},
		{[]string{"codex", "exec", "--", "-c", "model_provider=custom"}, false},
		{[]string{"codex", "exec"}, false},
	}
	for _, tc := range cases {
		if got := ChoosesProvider(tc.args); got != tc.want {
			t.Errorf("ChoosesProvider(%v)=%v want %v", tc.args, got, tc.want)
		}
	}
}
