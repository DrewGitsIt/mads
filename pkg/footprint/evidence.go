package footprint

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// EvidenceLimits caps what GatherEvidence returns, so a prompt built from it
// stays small however big the work is. A zero field takes its default.
type EvidenceLimits struct {
	Subjects  int // commit subjects listed (default 30)
	SubjectsB int // bytes across those subjects (default 2000)
	StatB     int // bytes of diffstat (default 1500)
	Files     int // files given a central-status line (default 40)
	FilesB    int // bytes across those lines (default 2500)
	HunkB     int // bytes of diff shown per changed-since file (default 500)
	HunksB    int // bytes of diff shown in all (default 3000)
}

func (l EvidenceLimits) withDefaults() EvidenceLimits {
	def := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&l.Subjects, 30)
	def(&l.SubjectsB, 2000)
	def(&l.StatB, 1500)
	def(&l.Files, 40)
	def(&l.FilesB, 2500)
	def(&l.HunkB, 500)
	def(&l.HunksB, 3000)
	return l
}

// File statuses (FileEvidence.Status): does central still contain the work's
// change to the file?
const (
	// FileInCentral: central's version equals the work's.
	FileInCentral = "in central"
	// FileChanged: central's version differs from the work's and central
	// changed the file since the work branched (or the work has no common
	// ancestor with central): the change may have been rewritten.
	FileChanged = "changed since"
	// FileAbsent: central still has the file as it was when the work
	// branched: the work's change is not there.
	FileAbsent = "absent"
)

// FileEvidence is one file the work changed and how central stands on it.
type FileEvidence struct {
	Path   string
	Status string
	// Hunk is a small piece of `git diff <central> <tip> -- <path>` for a
	// FileChanged file, within the limits; "" otherwise.
	Hunk string
}

// Evidence is what the T3 job shows FastModel about a bag, all from git and
// all bounded (EvidenceLimits).
type Evidence struct {
	// Subjects are the commit subjects not in central, newest first.
	Subjects []string
	// DiffStat is `git diff --stat` of the work against its merge base with
	// central (against central itself when they share no history).
	DiffStat string
	// Files is each changed file's standing in central, in path order.
	Files []FileEvidence
	// MoreFiles counts changed files past the limit.
	MoreFiles int
	// NoBase: some head shares no history with central.
	NoBase bool
}

// RevParse resolves rev (a branch, ref or sha) in repo to a full sha.
func RevParse(ctx context.Context, repo, rev string) (string, error) {
	return git(ctx, repo, "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
}

// GatherEvidence reads the work's content evidence from git: commit subjects,
// the diffstat against the merge base with central, and, for every file the
// work changed, whether central still has that change. tips maps the bag's
// member branches to their tip shas; central is the central ref or sha. It
// only reads. Errors on single files degrade to fewer facts, not a failure:
// only an unreadable central is an error.
func GatherEvidence(ctx context.Context, repo, central string, tips map[string]string, lim EvidenceLimits) (Evidence, error) {
	lim = lim.withDefaults()
	var ev Evidence
	cSHA, err := RevParse(ctx, repo, central)
	if err != nil {
		return ev, err
	}

	// Heads: member tips that aren't an ancestor of another member's tip.
	branches := make([]string, 0, len(tips))
	for b := range tips {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	var heads []string
	seen := map[string]bool{}
	for _, b := range branches {
		tip := tips[b]
		if seen[tip] {
			continue
		}
		seen[tip] = true
		covered := false
		for _, o := range branches {
			if tips[o] != tip {
				if _, err := git(ctx, repo, "merge-base", "--is-ancestor", tip, tips[o]); err == nil {
					covered = true
					break
				}
			}
		}
		if !covered {
			heads = append(heads, tip)
		}
	}

	// Subjects: everything on a tip that central lacks, newest first.
	args := []string{"log", "--no-merges", "--format=%s", "--date-order"}
	for _, b := range branches {
		args = append(args, tips[b])
	}
	args = append(args, "^"+cSHA)
	if out, err := git(ctx, repo, args...); err == nil {
		used := 0
		for _, l := range lines(out) {
			l = clip(l, 160)
			if len(ev.Subjects) >= lim.Subjects || used+len(l) > lim.SubjectsB {
				break
			}
			used += len(l) + 1
			ev.Subjects = append(ev.Subjects, l)
		}
	}

	// Per head: diffstat and per-file standing.
	files := map[string]FileEvidence{}
	var stat strings.Builder
	for _, head := range heads {
		base, berr := git(ctx, repo, "merge-base", cSHA, head)
		from := base
		if berr != nil {
			ev.NoBase = true
			from = cSHA
		}
		if out, err := git(ctx, repo, "diff", "--stat", "--stat-width=100", "--stat-name-width=70", from, head); err == nil {
			stat.WriteString(out)
			stat.WriteByte('\n')
		}
		names, err := git(ctx, repo, "diff", "--name-only", "--no-renames", from, head)
		if err != nil {
			continue
		}
		for _, p := range lines(names) {
			if _, ok := files[p]; ok {
				continue
			}
			files[p] = FileEvidence{Path: p, Status: fileStatus(ctx, repo, base, cSHA, head, p, berr == nil)}
		}
	}
	ev.DiffStat = clip(strings.TrimSpace(stat.String()), lim.StatB)

	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	used, hunks := 0, 0
	for _, p := range paths {
		f := files[p]
		line := len(f.Path) + len(f.Status) + 4
		if len(ev.Files) >= lim.Files || used+line > lim.FilesB {
			ev.MoreFiles = len(paths) - len(ev.Files)
			break
		}
		used += line
		if f.Status == FileChanged && hunks < lim.HunksB {
			if head := headFor(ctx, repo, heads, p); head != "" {
				if d, err := git(ctx, repo, "diff", "--no-renames", "-U1", cSHA, head, "--", p); err == nil {
					room := min(lim.HunkB, lim.HunksB-hunks)
					if i := strings.Index(d, "@@"); i >= 0 {
						d = d[i:] // drop the diff/index/---/+++ header
					}
					f.Hunk = clip(d, room)
					hunks += len(f.Hunk)
				}
			}
		}
		ev.Files = append(ev.Files, f)
	}
	return ev, nil
}

// headFor is the first head that touches path (differs from central there).
func headFor(ctx context.Context, repo string, heads []string, path string) string {
	for _, h := range heads {
		if _, err := git(ctx, repo, "cat-file", "-e", h+":"+path); err == nil {
			return h
		}
	}
	if len(heads) > 0 {
		return heads[0]
	}
	return ""
}

// fileStatus compares path at the work's head with central and, when there is
// a merge base, with the base.
func fileStatus(ctx context.Context, repo, base, central, head, path string, haveBase bool) string {
	if _, err := git(ctx, repo, "diff", "--quiet", central, head, "--", path); err == nil {
		return FileInCentral
	}
	if haveBase {
		if _, err := git(ctx, repo, "diff", "--quiet", base, central, "--", path); err == nil {
			return FileAbsent
		}
	}
	return FileChanged
}

// clip cuts s to at most n bytes on a rune boundary, marking the cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 3 {
		return ""
	}
	cut := n - 3
	for cut > 0 && !isRuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// String is a compact rendering of the per-file standing, for logs.
func (f FileEvidence) String() string { return fmt.Sprintf("%s: %s", f.Path, f.Status) }
