package main

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

var wantDead = []string{
	"pkg/contracts/permission.go:108 EffectiveIntentsWithDenials",
	"pkg/contracts/toolintent.go:108 trimSpace",
	"pkg/contracts/toolintent.go:95 LegacyCommandToIntent",
	"pkg/localauth/door.go:175 Door.Authenticate",
	"pkg/localauth/token.go:425 OwnerUID",
	"pkg/sessionwt/land.go:44 LandSteps",
	"services/router/internal/api/stream_forward.go:354 server.postJSONToChild",
	"services/update/updateservicetest/updateservicetest.go:49 Service.SetBusy",
}

func deadKeys(ds []deadFunc) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Path+":"+strconv.Itoa(d.Line)+" "+d.Name)
	}
	slices.Sort(out)
	return out
}

// Hand-confirmed: `deadcode -test` leaves exactly these 8 unreachable funcs
// once ui/node_modules/flatted's Go package (present in the fixture) is
// excluded.
func TestFactDeadcodeTestModeYieldsEight(t *testing.T) {
	root := "/ROOT"
	ds, err := parseDeadcodeJSON(open(t, "deadcode.json"), root, "deadcode.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := deadKeys(ds); !slices.Equal(got, wantDead) {
		t.Errorf("json: got\n%v\nwant\n%v", got, wantDead)
	}
	ds, err = parseDeadcodeText(open(t, "deadcode.txt"), root, "deadcode.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := deadKeys(ds); !slices.Equal(got, wantDead) {
		t.Errorf("text (grouped form): got\n%v\nwant\n%v", got, wantDead)
	}
}

func TestDeadcodeFindingsSpanTheFunction(t *testing.T) {
	// The span comes from parsing the source, so this uses the synthetic
	// package: the repo's own dead functions get deleted (that is what
	// finding them is for), and a test that read them would break each time.
	ds, err := parseDeadcodeJSON(open(t, "repo/foo-deadcode.json"), "/ROOT", "foo-deadcode.json")
	if err != nil {
		t.Fatal(err)
	}
	fs := deadcodeFindings(ds, newGoSrc("testdata/repo"))
	f := findOne(t, fs, func(f Finding) bool { return f.Symbol == "Dead" })
	if f.Path != "pkg/foo/foo.go" || f.Line != 12 || f.EndLine <= 12 || f.Kind != "unreachable_func" {
		t.Errorf("Dead finding = %+v", f)
	}
	if f.Raw.Ptr == "" {
		t.Errorf("finding without a raw pointer: %+v", f)
	}
}

func TestDeadcodeFlatTextAndAbsolutePaths(t *testing.T) {
	in := "/ROOT/pkg/a/a.go:3:6: unreachable func: F\nui/node_modules/x/y.go:1:1: unreachable func: G\n"
	ds, err := parseDeadcodeText(strings.NewReader(in), "/ROOT", "x")
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || ds[0].Path != "pkg/a/a.go" || ds[0].Name != "F" || ds[0].Raw.Line != 1 {
		t.Errorf("got %+v", ds)
	}
}
