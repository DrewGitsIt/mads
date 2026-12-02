package installdir

import (
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	mb "github.com/drewkidwell/mads/pkg/buildinfo"
)

var versionFlag = regexp.MustCompile(`github\.com/drewkidwell/mads/pkg/buildinfo\.version=([^\s'"]+)`)

// binaryVersion reads the version stamped into a Go binary and its commit,
// without running it. Version is "unstamped" when the build had no stamp.
func binaryVersion(path string) (version, commit string, err error) {
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	version = mb.Unstamped
	for _, s := range bi.Settings {
		switch s.Key {
		case "-ldflags":
			if m := versionFlag.FindStringSubmatch(s.Value); m != nil {
				version = m[1]
			}
		case "vcs.revision":
			commit = s.Value
		}
	}
	return version, commit, nil
}

// buildInfo is the VERSION.json content (less the install time) for the
// binaries in bin: the top-level version is mads's own.
func buildInfo(bin string) (Info, error) {
	in := Info{Services: map[string]string{}}
	for _, p := range Programs {
		v, c, err := binaryVersion(filepath.Join(bin, p))
		if err != nil {
			if p == "mads" {
				return in, fmt.Errorf("read the version of bin/mads: %w", err)
			}
			in.Services[p] = Unreadable
			continue
		}
		in.Services[p] = v
		if p == "mads" {
			in.Version, in.Commit = v, c
		}
	}
	in.Dirty = mb.IsDirty(in.Version)
	return in, nil
}

// runningExecutables lists the executable path of every process this user
// can see, except this one: /proc/*/exe on Linux, `ps -axo pid=,comm=`
// (full paths on macOS) elsewhere. This process is left out so `mads
// versions` run from an install doesn't count as using it.
func runningExecutables() ([]string, error) {
	self := strconv.Itoa(os.Getpid())
	if ents, err := os.ReadDir("/proc"); err == nil {
		if _, err := os.Readlink("/proc/self/exe"); err == nil {
			var out []string
			for _, e := range ents {
				if _, err := strconv.Atoi(e.Name()); err != nil || e.Name() == self {
					continue
				}
				// Other users' processes can't be read; they can't be
				// running out of this user's MADS_HOME anyway.
				if p, err := os.Readlink("/proc/" + e.Name() + "/exe"); err == nil {
					out = append(out, strings.TrimSuffix(p, " (deleted)"))
				}
			}
			return out, nil
		}
	}
	b, err := exec.Command("ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		pid, comm, ok := strings.Cut(strings.TrimSpace(l), " ")
		if comm = strings.TrimSpace(comm); ok && pid != self && filepath.IsAbs(comm) {
			out = append(out, comm)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ps listed no processes with full paths")
	}
	return out, nil
}

// Describe is the VERSION.json content (less the install time) for the
// programs in bin, read from their build info. Release tooling
// (tools/release) writes VERSION.json with it, so the file in a tarball
// is what `mads versions install` would compute itself.
func Describe(bin string) (Info, error) { return buildInfo(bin) }
