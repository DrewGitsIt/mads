package shellwatch

import (
	"encoding/json"
	"testing"
)

// ReadOnly is a filter for cost, never for correctness: a command it calls
// read-only is never looked at, so its writes would miss the ledger. These
// tables exercise the tokenizer the way a model writes commands — no spaces
// around operators, tabs, trailing whitespace, quoting — and every command
// that writes anything must come back false.

// Commands that write, or can't be vouched for, however they are spaced.
var tokenizerWrites = []string{
	// Redirects with no space before, between, or after.
	"ls>out", "ls>>out", "ls >>out", "ls>>  out", "ls>|out", "ls >| out",
	"ls 2>out", "ls 2>>out", "ls&>out", "ls >&out", "ls>&out", "ls >&a",
	"ls >\tout", "ls >  out", "ls >'out'", `ls >"out"`, "ls >", "ls > ", "ls >>",
	"cat a>b", "cat a >b", "cat a> b",
	// A write after an operator, with and without spaces around it.
	"ls||touch x", "ls ||touch x", "ls|| touch x", "ls  ||  touch x",
	"ls&&touch x", "cat a&&rm b", "cat a && rm b", "cat a &&rm b", "cat a&& rm b",
	"ls;touch x", "ls ;touch x", "ls; touch x", "ls\ntouch x", "ls\n\ntouch x",
	"ls|tee x", "ls | tee x", "ls|touch x", "ls&touch x", "ls & touch x",
	"ls &>out", "ls |& tee x",
	// A write after a redirect to /dev/null: the redirect must not swallow
	// whatever follows it.
	"ls >/dev/null;touch x", "ls >/dev/null&&touch x", "ls >/dev/null||touch x",
	"ls>/dev/null|tee x", "ls >/dev/null\ntouch x", "ls 2>/dev/null&&rm x",
	"ls >>/dev/null;rm x", "ls 2>&1;rm x", "ls 2>&1&&rm x", "ls 2>&1|tee x",
	"cat <in;touch x", "cat < in && rm x", "cat <in\nrm x", "cat <&0;rm x",
	// Trailing whitespace changes nothing about a write.
	"touch x ", "touch x\t", "touch x\n", "rm x   ", "ls ; rm x ", "sed -i s/a/b/ f ",
	// A program name that is only a descriptor-looking redirect's word.
	"rm>/dev/null", "touch>/dev/null", "mv a b>/dev/null",
	// Shell wrappers and substitutions inside quotes.
	`bash -c 'rm x'`, `echo "$(rm x)"`, "echo `rm x`", `echo "` + "`rm x`" + `"`, "echo $(rm x)",
	"echo $(rm x)>/dev/null", "echo ${x:-$(rm y)}", "echo $(",
	// Heredocs, herestrings, process substitution, groups.
	"cat <<EOF\nhi\nEOF", "cat<<EOF", "cat <<", "cat<<", "cat <<< word", "cat<<<word", "cat<(ls)", "cat <(ls)",
	"(ls)", "{ ls; }", "ls &&{ rm x; }",
	// Unterminated or hostile quoting.
	"echo 'abc", `echo "abc`, `echo "abc\`, `echo "$`, "echo '", `echo "`,
	"ls ; echo 'a", "echo \"a\" 'b",
	// Assignments that are not assignments (the "program" is unknown).
	"=bar", "1A=x ls", "A-B=1 ls", "A@=1 ls", "@A=1 ls",
	// Not-read-only programs and arguments reached through odd spelling.
	"'rm' x", `"touch" x`, `r"m" x`, `ls; 'rm' x`, "git", "git -C", "git stash", "git stash pop",
	"git -C /r commit -m x", "git log --output=x",
	"uniq in out", "uniq -c in out", "sort -o out in", "sort -oout in", "sed -i s/a/b/ f", "sed -ibak s/a/b/ f",
	"sed -n 'w out' f", "sed 's/a/b/;w out' f", "find . -delete", "find . -exec rm {} ;",
	"go test ./...", "go", "env X=1 rm f", "FOO=bar rm x", "FOO=bar BAR=baz touch x",
	// A comment ends at the newline, not at the end of the command; a # in the
	// middle of a word is not a comment.
	"ls # c\nrm x", "echo a#b > out", "ls #c\ntouch x",
}

// Commands that only read, however they are spaced.
var tokenizerReads = []string{
	// Operators with no space around them.
	"ls&&cat a", "ls||cat a", "cat a&&ls", "cat a||ls", "ls|wc", "ls|wc -l|head",
	"ls;cat a", "ls&&ls&&ls", "ls\ncat a", "ls&", "ls &", "ls ;", "ls;",
	// Whitespace: trailing, leading, tabs, runs.
	"ls ", "ls\t", "ls\n", "ls \n", "  ls  ", "\tls\t", "git status \n", "ls   -la", "ls\t-la",
	// Redirects to /dev/null or a descriptor, however spaced.
	"ls>/dev/null", "ls >/dev/null", "ls > /dev/null", "ls >\t/dev/null", "ls >   /dev/null",
	"ls >> /dev/null", "ls>>/dev/null", "ls >>/dev/null", "ls >|/dev/null", "ls &>/dev/null",
	"ls 2>/dev/null", "ls 2>&1", "ls 2>& 1", "ls>&2", "ls >&-", "ls >&0", "ls >&9", "ls 1>&2",
	"ls >'/dev/null'", `ls >"/dev/null"`,
	"ls 2>/dev/null|wc", "ls >/dev/null;ls", "ls >/dev/null&&ls", "ls >/dev/null\nls",
	"cat </dev/null", "cat < in", "cat <in", "cat <\tin", "cat <in;ls", "cat <in&&ls", "cat <&0", "cat <& 0",
	// Quoting.
	"echo ''", `echo ""`, "echo 'a b' c", `echo "a b" c`, `echo "say \"hi\""`, `echo "x\" > out"`,
	`echo 'a > b'`, `echo "a > b"`, `echo "a; rm x"`, `echo "cost: $5"`, `echo "$HOME"`, "echo $HOME", "echo $",
	"'cat' a", `"cat" a`, `c"a"t a`, "echo a#b", "echo a\\ b", "ca\\\nt a", "echo a\\>b",
	"echo a{b,c}", "echo ${HOME}", "ls ${HOME}/x",
	// Assignments, valid names only.
	"FOO=bar ls", "A=1 B=2 ls", "FOO=bar", "_X=1 ls", "a=1 ls", "z=1 ls", "A0=1 ls", "A9=1 ls", "Az_09=1 ls",
	// Programs with argument-dependent rules.
	"uniq in", "uniq -c in", "uniq", "sort in", "sort -u in", "sed -n 1p f", "sed s/a/b/ f", "find . -name x",
	"git --version", "git -c x=y log", "git -C /r log", "git -C /r -c x=y status", "git stash list", "git stash show",
	"git log --oneline", "git diff HEAD", "go vet ./...", "go version",
	// A trailing comment, and a comment line between commands.
	"ls # why", "ls #c\nls", "# nothing\nls",
}

func TestReadOnlyCommandNeverVouchesForAWrite(t *testing.T) {
	for _, c := range tokenizerWrites {
		if ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = true: a write would be dropped from the ledger", c)
		}
	}
}

func TestReadOnlyCommandRecognisesReads(t *testing.T) {
	for _, c := range tokenizerReads {
		if !ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = false, want true", c)
		}
	}
}

// Every prefix of a command line is a truncated one (a model's tool call can
// be cut anywhere): the tokenizer answers, never indexes past the end.
func TestReadOnlyCommandSurvivesTruncatedInput(t *testing.T) {
	check := func(c string) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("ReadOnlyCommand(%q) panicked: %v", c, r)
			}
		}()
		ReadOnlyCommand(c)
	}
	for _, full := range append(append([]string{}, tokenizerWrites...), tokenizerReads...) {
		for n := 0; n <= len(full); n++ {
			check(full[:n])
		}
	}
}

// Which characters may make up an assignment's name: letters and underscore,
// and digits after the first. Anything else makes the word a program name,
// which is unknown, so the command is not read-only.
func TestAssignmentNameCharacters(t *testing.T) {
	const valid, invalid = "AZaz_", "@[`{-/:"
	for _, ch := range valid {
		name := string(ch)
		if c := name + "=1 ls"; !ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = false", c)
		}
	}
	for _, ch := range valid + "09" {
		name := "A" + string(ch)
		if c := name + "=1 ls"; !ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = false", c)
		}
	}
	for _, ch := range invalid + "09" {
		name := string(ch)
		if c := name + "=1 ls"; ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = true: %q starts no assignment", c, name)
		}
	}
	for _, ch := range invalid {
		name := "A" + string(ch)
		if c := name + "=1 ls"; ReadOnlyCommand(c) {
			t.Errorf("ReadOnlyCommand(%q) = true: %q is no assignment name", c, name)
		}
	}
}

// An argv array is a shell wrapper only when it is exactly shell, -c or -lc,
// script; every other shape is judged as the words themselves.
func TestReadOnlyArgvShapes(t *testing.T) {
	cases := []struct {
		argv string
		want bool
	}{
		{`["bash","-c","ls"]`, true},
		{`["bash","-lc","ls"]`, true},
		{`["sh","-c","git status"]`, true},
		{`["zsh","-c","ls"]`, true},
		{`["dash","-c","ls"]`, true},
		{`["/bin/bash","-c","cat x"]`, true},
		{`["bash","-c","ls && cat x"]`, true},
		{`["bash","-c","rm x"]`, false},
		{`["bash","-lc","rm x"]`, false},
		{`["bash","-c","ls>out"]`, false},
		{`["bash","-lc","ls||touch x"]`, false},
		{`["sh","-c","cat a&&rm b"]`, false},
		{`["bash","-x","ls"]`, false},
		{`["bash","-l","ls"]`, false},
		{`["bash","-cl","ls"]`, false},
		{`["bash","-c"]`, false},
		{`["bash","ls"]`, false},
		{`["fish","-c","ls"]`, false},
		{`["env","-c","ls"]`, false},
		{`["ls","-la"]`, true},
		{`["cat","-c","x"]`, true},
		{`["rm","-c","x"]`, false},
		{`[]`, false},
		{`[""]`, false},
		{`7`, false},
	}
	for _, c := range cases {
		in := json.RawMessage(`{"command":` + c.argv + `}`)
		if got := ReadOnly(in); got != c.want {
			t.Errorf("ReadOnly(command=%s) = %v, want %v", c.argv, got, c.want)
		}
	}
	if !ReadOnly(json.RawMessage(`{"cmd":["sh","-c","ls"]}`)) {
		t.Error("an argv under the cmd key was not read")
	}
}
