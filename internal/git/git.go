package git

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Client runs git for the repository workDir is in. Every command runs from
// the repository root, so its output never depends on the directory arbor
// runs in (git ls-files, for one, only lists the files below the directory it
// runs in), and every path it takes or returns is relative to that root.
type Client struct {
	workDir string
	root    string // the repository root, once found (see command)
}

func NewClient(workDir string) *Client {
	if workDir == "" {
		workDir = "."
	}
	return &Client{workDir: workDir}
}

// command returns a git command run from the repository root (from workDir
// outside a repository, where it fails like any git command).
func (c *Client) command(args ...string) *exec.Cmd {
	if c.root == "" {
		find := exec.Command("git", "rev-parse", "--show-toplevel")
		find.Dir = c.workDir
		if out, err := find.Output(); err == nil {
			c.root = strings.TrimSpace(string(out))
		}
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = c.workDir
	if c.root != "" {
		cmd.Dir = c.root
	}
	return cmd
}

// IsGitRepo reports whether the working directory is inside a git repository
// (any subdirectory, a worktree or a submodule, where .git is a file); false
// when git is not installed.
func (c *Client) IsGitRepo() bool {
	cmd := c.command("rev-parse", "--git-dir")
	return cmd.Run() == nil
}

// HasCommits checks if the repository has any commits
func (c *Client) HasCommits() bool {
	if !c.IsGitRepo() {
		return false
	}

	cmd := c.command("rev-parse", "HEAD")
	err := cmd.Run()
	return err == nil
}

// DefaultBaseRefs are the branches tried, in order, when no base ref is
// configured: the usual names of the branch work gets merged into.
var DefaultBaseRefs = []string{"master", "main"}

// ResolveBaseRef returns the ref changes are measured from. A configured ref
// must exist; with none configured, the first existing DefaultBaseRefs branch
// is used. origin/HEAD is deliberately not consulted: only `git clone` creates
// it, so it is missing in many checkouts.
func (c *Client) ResolveBaseRef(ref string) (string, error) {
	if ref != "" {
		if !c.refExists(ref) {
			return "", fmt.Errorf("base ref %q not found; set --base-ref or config.base_ref", ref)
		}
		return ref, nil
	}
	for _, candidate := range DefaultBaseRefs {
		if c.refExists(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("base ref not found (tried %s); set --base-ref or config.base_ref",
		strings.Join(DefaultBaseRefs, ", "))
}

// refExists reports whether ref resolves to a commit.
func (c *Client) refExists(ref string) bool {
	_, err := c.revParse(ref)
	return err == nil
}

// MergeBase returns the commit where HEAD's history split from ref
// (`git merge-base <ref> HEAD`). When ref is an ancestor of HEAD (e.g. HEAD~1,
// or the branch itself), that is ref's own commit.
func (c *Client) MergeBase(ref string) (string, error) {
	cmd := c.command("merge-base", ref, "HEAD")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to find merge base of %q and HEAD: %w", ref, err)
	}
	return strings.TrimSpace(string(output)), nil
}

// ChangedSince returns the point changes are measured from, plus every file
// changed from it to the working tree (untracked, not ignored files included),
// as git names them: relative to the repository root, wherever it runs. A
// moved file is listed under its old and its new path (--no-renames).
//
// That point is always the merge base of baseRef (resolved with
// ResolveBaseRef) and HEAD, wherever HEAD is: one rule, whatever the branch or
// the way commits were merged.
//   - On a branch: where it split from baseRef, so every commit on the branch
//     plus uncommitted changes count.
//   - On baseRef itself the merge base is HEAD: only uncommitted changes count.
//     To measure what a push to the base branch brought in (one commit or
//     many, merged, squashed, rebased or fast-forwarded), pass the commit
//     before the push as baseRef (CI: the push event's "before" commit): an
//     ancestor of HEAD is its own merge base.
func (c *Client) ChangedSince(baseRef string) (string, []string, error) {
	if !c.IsGitRepo() {
		return "", nil, fmt.Errorf("not in a git repository")
	}
	if !c.HasCommits() {
		return "", nil, fmt.Errorf("no commits found in repository")
	}

	ref, err := c.ResolveBaseRef(baseRef)
	if err != nil {
		return "", nil, err
	}
	base, err := c.MergeBase(ref)
	if err != nil {
		return "", nil, err
	}

	cmd := c.command("diff", "-z", "--no-renames", "--name-only", base)
	output, err := cmd.Output()
	if err != nil {
		return "", nil, fmt.Errorf("failed to get changed files: %w", err)
	}
	// git diff never lists untracked files: new files count as changed too.
	untracked, err := c.untrackedFiles()
	if err != nil {
		return "", nil, err
	}
	return base, append(splitFiles(output), untracked...), nil
}

// untrackedFiles returns the files of the whole repository that are not
// tracked and not ignored, with repository-relative paths like git diff
// --name-only.
func (c *Client) untrackedFiles() ([]string, error) {
	cmd := c.command("ls-files", "-z", "--others", "--exclude-standard")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to list untracked files: %w", err)
	}
	return splitFiles(output), nil
}

// revParse resolves a revision to its commit hash.
func (c *Client) revParse(rev string) (string, error) {
	cmd := c.command("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("unknown revision %q", rev)
	}
	return strings.TrimSpace(string(out)), nil
}

// ShowFile returns the content of path (relative to the repository root, as
// git names it) at ref. It returns an error wrapping os.ErrNotExist when the
// file does not exist at that ref.
func (c *Client) ShowFile(ref, path string) ([]byte, error) {
	spec := ref + ":" + path

	exists := c.command("cat-file", "-e", spec)
	if exists.Run() != nil {
		return nil, fmt.Errorf("%s at %s: %w", path, ref, os.ErrNotExist)
	}

	cmd := c.command("show", spec)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to read %s at %s: %w", path, ref, err)
	}
	return output, nil
}

// splitFiles turns the output of a git command run with -z into its file
// names. With -z git prints every name as it is, ended by a NUL; without it,
// a name with unusual characters (é, ", \) comes quoted and escaped.
func splitFiles(output []byte) []string {
	files := []string{}
	for _, name := range strings.Split(string(output), "\x00") {
		if name != "" {
			files = append(files, name)
		}
	}
	return files
}

// GetWorkingDirectory returns the top-level directory of the repository
func (c *Client) GetWorkingDirectory() (string, error) {
	if !c.IsGitRepo() {
		return "", fmt.Errorf("not in a git repository")
	}

	cmd := c.command("rev-parse", "--show-toplevel")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get working directory: %w", err)
	}

	return strings.TrimSpace(string(output)), nil
}

// GetCurrentBranch returns the current branch name
func (c *Client) GetCurrentBranch() (string, error) {
	if !c.IsGitRepo() {
		return "", fmt.Errorf("not in a git repository")
	}

	cmd := c.command("rev-parse", "--abbrev-ref", "HEAD")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w", err)
	}

	return strings.TrimSpace(string(output)), nil
}

// HeadCommit returns the full hash of the commit checked out (HEAD), or an
// error outside a git repository or in one without commits.
func (c *Client) HeadCommit() (string, error) {
	return c.revParse("HEAD")
}

// IsCleanWorkingTree reports whether no tracked file has uncommitted changes.
// Untracked files don't count (like git describe --dirty).
func (c *Client) IsCleanWorkingTree() (bool, error) {
	if !c.IsGitRepo() {
		return false, fmt.Errorf("not in a git repository")
	}

	cmd := c.command("status", "--porcelain", "--untracked-files=no")
	output, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("failed to check working tree status: %w", err)
	}

	return strings.TrimSpace(string(output)) == "", nil
}
