package builder

import (
	"testing"
)

func TestShellJoin(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{[]string{"docker", "build", "-t", "a/b:1.0", "--label", "image.version=1.0", "."},
			"docker build -t a/b:1.0 --label image.version=1.0 ."},
		{[]string{"sh", "-c", "echo $X | y"}, `sh -c 'echo $X | y'`},
		{[]string{"echo", "it's"}, `echo 'it'\''s'`},
		{[]string{"echo", ""}, `echo ''`},
	}
	for _, tt := range tests {
		if got := ShellJoin(tt.args); got != tt.want {
			t.Errorf("ShellJoin(%q) = %s, want %s", tt.args, got, tt.want)
		}
	}
}
