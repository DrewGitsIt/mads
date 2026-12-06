package main

import "testing"

func TestGotestsumSlowestAndLeaves(t *testing.T) {
	ts, err := parseGotestsum(open(t, "gotestsum.jsonl"), realModule, "gotestsum.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// Package-level events carry no Test and are skipped; 8 test events remain.
	if len(ts) != 8 {
		t.Fatalf("parsed %d tests, want 8", len(ts))
	}
	sl := slowest(ts, 3)
	if len(sl) != 3 {
		t.Fatalf("slowest = %d, want 3", len(sl))
	}
	if sl[0].Test != "TestAutoDownloadStagesTheAppWhenTheShellAppearsLater" || sl[0].Elapsed != 10.24 || sl[0].Pkg != "services/update/internal/api" {
		t.Errorf("slowest[0] = %+v", sl[0])
	}
	for _, s := range sl {
		if s.Test == "TestParent" {
			t.Errorf("TestParent has subtests: its elapsed includes theirs and must not rank as a leaf")
		}
	}
	if sl[1].Test != "TestStageRejectsUnsafeTarballs" || sl[2].Test != "TestStageVersionMismatch" {
		t.Errorf("order = %s, %s", sl[1].Test, sl[2].Test)
	}
}

func TestGotestsumFindingsLocateTests(t *testing.T) {
	ts, err := parseGotestsum(open(t, "gotestsum.jsonl"), realModule, "gotestsum.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	src := newGoSrc("testdata/repo")
	fs := testFindings(ts, src, 1.0)
	fail := findOne(t, fs, func(f Finding) bool { return f.Kind == "test_failed" })
	if fail.Symbol != "TestLive" || fail.Path != "pkg/foo/foo_test.go" || fail.Line != 5 || fail.EndLine != 9 {
		t.Errorf("failed finding = %+v", fail)
	}
	if n := countKind(fs, "slow_test"); n != 2 { // 10.24s and 1.63s; 0.85s is under the 1s bar
		t.Errorf("slow_test findings = %d, want 2", n)
	}
	// Tests whose file is not in the (synthetic) tree keep the package dir as path.
	slow := findOne(t, fs, func(f Finding) bool { return f.Symbol == "TestStageRejectsUnsafeTarballs" })
	if slow.Path != "pkg/update" || slow.Raw.Line == 0 {
		t.Errorf("slow finding = %+v", slow)
	}
}
