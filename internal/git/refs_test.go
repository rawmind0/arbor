package git

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/rawmind0/arbor/test/testutil"
)

// newRepo creates a repository on branch with one commit containing a.txt.
func newRepo(t *testing.T, branch string) *testutil.Repo {
	t.Helper()
	r := testutil.NewRepo(t, branch)
	r.Write("a.txt", "one\n")
	r.Commit("init")
	return r
}

func TestResolveBaseRef(t *testing.T) {
	t.Run("defaults to master", func(t *testing.T) {
		r := newRepo(t, "master")
		r.Git("branch", "main")
		if got, err := NewClient(r.Dir).ResolveBaseRef(""); err != nil || got != "master" {
			t.Fatalf("ResolveBaseRef(\"\") = %q, %v; want master", got, err)
		}
	})
	t.Run("falls back to main", func(t *testing.T) {
		r := newRepo(t, "main")
		if got, err := NewClient(r.Dir).ResolveBaseRef(""); err != nil || got != "main" {
			t.Fatalf("ResolveBaseRef(\"\") = %q, %v; want main", got, err)
		}
	})
	t.Run("no default branch", func(t *testing.T) {
		r := newRepo(t, "develop")
		_, err := NewClient(r.Dir).ResolveBaseRef("")
		if err == nil || !strings.Contains(err.Error(), "base ref not found") {
			t.Fatalf("ResolveBaseRef(\"\") error = %v, want 'base ref not found'", err)
		}
	})
	t.Run("explicit ref", func(t *testing.T) {
		r := newRepo(t, "develop")
		if got, err := NewClient(r.Dir).ResolveBaseRef("develop"); err != nil || got != "develop" {
			t.Fatalf("ResolveBaseRef(develop) = %q, %v", got, err)
		}
	})
	t.Run("unknown explicit ref", func(t *testing.T) {
		r := newRepo(t, "master")
		_, err := NewClient(r.Dir).ResolveBaseRef("nope")
		if err == nil || !strings.Contains(err.Error(), `base ref "nope" not found`) {
			t.Fatalf("ResolveBaseRef(nope) error = %v", err)
		}
	})
}

func TestMergeBase(t *testing.T) {
	r := newRepo(t, "master")
	fork := r.Git("rev-parse", "HEAD")
	r.Git("checkout", "-q", "-b", "feature")
	r.Write("b.txt", "b\n")
	r.Commit("feature work")
	r.Git("checkout", "-q", "master")
	r.Write("c.txt", "c\n")
	r.Commit("master moves on")
	r.Git("checkout", "-q", "feature")

	c := NewClient(r.Dir)
	if got, err := c.MergeBase("master"); err != nil || got != fork {
		t.Fatalf("MergeBase(master) = %q, %v; want fork point %q", got, err, fork)
	}
	// An ancestor of HEAD is its own merge base.
	if got, err := c.MergeBase("HEAD~1"); err != nil || got != fork {
		t.Fatalf("MergeBase(HEAD~1) = %q, %v; want %q", got, err, fork)
	}
}

func changedSince(t *testing.T, r *testutil.Repo, ref string) (string, []string) {
	t.Helper()
	base, files, err := NewClient(r.Dir).ChangedSince(ref)
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return base, files
}

// On a branch: everything since the merge base — every commit plus uncommitted.
func TestChangedSince_Branch(t *testing.T) {
	r := newRepo(t, "master")
	r.Git("checkout", "-q", "-b", "feature")
	r.Write("b.txt", "b\n")
	r.Commit("first")
	r.Write("c.txt", "c\n")
	r.Commit("second")
	r.Write("a.txt", "uncommitted\n")

	base, files := changedSince(t, r, "")
	if want := r.Git("rev-parse", "master"); base != want {
		t.Errorf("base = %q, want master %q", base, want)
	}
	if want := []string{"a.txt", "b.txt", "c.txt"}; !slices.Equal(files, want) {
		t.Errorf("files = %v, want %v", files, want)
	}
}

// On the base branch itself the merge base is HEAD: the same rule as on a
// branch, so only uncommitted changes (untracked files too) count, never a
// guess at what the last commit or push brought in.
func TestChangedSince_BaseBranch(t *testing.T) {
	r := newRepo(t, "master")
	r.Write("b.txt", "b\n")
	r.Commit("second")

	base, files := changedSince(t, r, "")
	if want := r.Git("rev-parse", "HEAD"); base != want {
		t.Errorf("base = %q, want HEAD %q", base, want)
	}
	if len(files) != 0 {
		t.Errorf("clean tree: files = %v, want none", files)
	}
	r.Write("a.txt", "uncommitted\n")
	r.Write("stray.log", "x\n")
	if _, files := changedSince(t, r, ""); !slices.Equal(files, []string{"a.txt", "stray.log"}) {
		t.Errorf("uncommitted: files = %v, want [a.txt stray.log]", files)
	}
}

// What a push to the base branch brought in is measured from the commit
// before it (CI's "before" commit), however the commits got there: every
// commit counts (not only the last), and an untracked file adds to them
// instead of replacing them.
func TestChangedSince_BaseBranchPush(t *testing.T) {
	for name, merge := range map[string][]string{
		"merge commit": {"merge", "-q", "--no-ff", "feature", "-m", "merge"},
		"fast-forward": {"merge", "-q", "--ff-only", "feature"},
		"squash":       {"merge", "-q", "--squash", "feature"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t, "master")
			before := r.Git("rev-parse", "HEAD")
			r.Git("checkout", "-q", "-b", "feature")
			r.Write("b.txt", "b\n")
			r.Commit("first")
			r.Write("c.txt", "c\n")
			r.Commit("second")
			r.Git("checkout", "-q", "master")
			r.Git(merge...)
			if name == "squash" {
				r.Commit("squashed")
			}
			r.Write("stray.log", "x\n")

			base, files := changedSince(t, r, before)
			if base != before {
				t.Errorf("base = %q, want the commit before the push %q", base, before)
			}
			if want := []string{"b.txt", "c.txt", "stray.log"}; !slices.Equal(files, want) {
				t.Errorf("files = %v, want %v", files, want)
			}
		})
	}
}

// Untracked (not ignored) files count as changes, like any uncommitted change.
func TestChangedSince_UntrackedFiles(t *testing.T) {
	r := newRepo(t, "master")
	r.Write(".gitignore", "*.log\n")
	r.Commit("ignore logs")
	r.Git("checkout", "-q", "-b", "feature")
	r.Write("new.txt", "new\n")
	r.Write("ignored.log", "x\n")
	if _, files := changedSince(t, r, ""); !slices.Equal(files, []string{"new.txt"}) {
		t.Errorf("files = %v, want [new.txt]", files)
	}
}

func TestShowFile(t *testing.T) {
	r := newRepo(t, "master")
	r.Write("a.txt", "two\n")
	r.Commit("second")

	c := NewClient(r.Dir)
	got, err := c.ShowFile("HEAD~1", "a.txt")
	if err != nil || string(got) != "one\n" {
		t.Fatalf("ShowFile(HEAD~1, a.txt) = %q, %v; want \"one\\n\"", got, err)
	}
	// The path is the repository one, whatever directory the client runs in.
	r.Write("sub/b.txt", "b\n")
	r.Commit("add sub")
	if got, err := NewClient(r.Dir+"/sub").ShowFile("HEAD", "sub/b.txt"); err != nil || string(got) != "b\n" {
		t.Fatalf("ShowFile(HEAD, sub/b.txt) from sub = %q, %v", got, err)
	}
	if _, err := c.ShowFile("HEAD~1", "missing.txt"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ShowFile(missing) error = %v, want os.ErrNotExist", err)
	}
}

// Changed files are named as git names them, relative to the repository root,
// and cover the whole repository, whatever directory the client runs in:
// untracked files outside that directory too.
func TestChangedSince_RepositoryPaths(t *testing.T) {
	r := newRepo(t, "master")
	r.Write("sub/dir/b.txt", "one\n")
	r.Commit("add b")
	r.Git("checkout", "-q", "-b", "feature")
	r.Append("a.txt", "two\n")
	r.Append("sub/dir/b.txt", "two\n")
	r.Write("sub/dir/new.txt", "untracked\n")
	r.Write("other/new.txt", "untracked\n")

	want := []string{"a.txt", "other/new.txt", "sub/dir/b.txt", "sub/dir/new.txt"}
	for _, dir := range []string{r.Dir, r.Dir + "/sub", r.Dir + "/sub/dir"} {
		_, files, err := NewClient(dir).ChangedSince("")
		if err != nil {
			t.Fatalf("ChangedSince from %s: %v", dir, err)
		}
		slices.Sort(files)
		if !slices.Equal(files, want) {
			t.Errorf("ChangedSince from %s = %v, want %v", dir, files, want)
		}
	}
}

// A moved file is listed under its old and its new path: both folders changed.
func TestChangedSince_Rename(t *testing.T) {
	r := newRepo(t, "master")
	r.Git("checkout", "-q", "-b", "feature")
	r.Git("mv", "a.txt", "b.txt")
	r.Commit("move")
	if _, files := changedSince(t, r, ""); !slices.Equal(files, []string{"a.txt", "b.txt"}) {
		t.Errorf("files = %v, want [a.txt b.txt]", files)
	}
}

// File names are returned as they are, never quoted or escaped by git (as it
// does for é, " or \ without -z), committed or untracked.
func TestChangedSince_UnusualNames(t *testing.T) {
	r := newRepo(t, "master")
	r.Git("checkout", "-q", "-b", "feature")
	r.Write("café.txt", "x\n")
	r.Commit("add")
	r.Write(`a"b.txt`, "y\n")
	if _, files := changedSince(t, r, ""); !slices.Equal(files, []string{`a"b.txt`, "café.txt"}) {
		t.Errorf("files = %q, want [a\"b.txt café.txt]", files)
	}
}

// Untracked files don't make the working tree dirty (like git describe
// --dirty); a changed tracked file does.
func TestIsCleanWorkingTree(t *testing.T) {
	r := newRepo(t, "master")
	c := NewClient(r.Dir)
	r.Write("untracked.txt", "x\n")
	if clean, err := c.IsCleanWorkingTree(); err != nil || !clean {
		t.Fatalf("with an untracked file: clean = %v, %v; want true", clean, err)
	}
	r.Append("a.txt", "two\n")
	if clean, err := c.IsCleanWorkingTree(); err != nil || clean {
		t.Fatalf("with a changed tracked file: clean = %v, %v; want false", clean, err)
	}
}
