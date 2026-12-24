package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// followers are every place the Router subscribes to the event log
// (dataclient's Stream(ctx, since, sessionID, types)), each with where its
// since comes from. None may start at seq 0: a Router reader that does
// replays the whole log on every start, which is the bug
// docs/REACTIONS-DESIGN.md removed (zombie digests, wakes for crashes long
// recovered). A new subscription must follow from a head or a cursor read
// from current state, and be added here with that reason.
var followers = map[string]string{
	"internal/reaction/reaction.go:Engine.Run":            "EventsHead, then a sweep of every reader's marker",
	"internal/digestwatch/watcher.go:Watcher.Run":         "consumeForever from EventsHead, then the last seq seen",
	"internal/notify/notifier.go:Notifier.Run":            "consumeForever from EventsHead, then the last seq seen",
	"internal/hostaction/follow.go:FollowGrants":          "EventsHead, then the last seq seen",
	"internal/gitstate/gitstate.go:Service.follow":        "EventsHead, then the last seq seen",
	"internal/mesh/manager.go:Manager.watchPeers":         "LatestSeq of peer events, read before the peer list",
	"internal/api/events.go:server.handleStreamEvents":    "the UI's own subscription, proxied with the client's since",
	"internal/api/footprint_auto.go:Footprint.followAuto": "EventsHead, then the last seq seen",
}

// TestNoRouterReaderReplaysTheLog scans the Router's sources for event-log
// subscriptions: each must be a known follower (above), none may pass a
// literal 0 as since, and consumeForever must always be given a head.
//
// It is a syntactic net: it catches a new call site, and a literal 0 or
// nil head, but not a zero cursor threaded in through a variable or a
// closure. The behavioural regression net is the restart tests in
// internal/digestwatch: TestRestartOnSeededLogDoesNothing and
// TestRestartRepeatsNoSignalNoticeOrSynthesis.
func TestNoRouterReaderReplaysTheLog(t *testing.T) {
	seen := map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			where := filepath.ToSlash(path) + ":" + funcName(fn)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch name := calleeName(call); {
				case name == "Stream" && len(call.Args) == 4:
					seen[where] = true
					if _, ok := followers[where]; !ok {
						t.Errorf("%s: %s subscribes to the event log but isn't a known follower; follow from a head or a cursor, never 0, and list it in followers", fset.Position(call.Pos()), where)
					}
					if isZero(call.Args[1]) {
						t.Errorf("%s: %s subscribes from seq 0: that replays the whole log on every Router start", fset.Position(call.Pos()), where)
					}
				case name == "consumeForever" && len(call.Args) >= 5:
					if id, ok := call.Args[4].(*ast.Ident); ok && id.Name == "nil" {
						t.Errorf("%s: %s calls consumeForever without a head", fset.Position(call.Pos()), where)
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for where := range followers {
		if !seen[where] {
			t.Errorf("follower %s no longer subscribes: remove it from followers", where)
		}
	}
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name
	case *ast.Ident:
		return fun.Name
	}
	return ""
}

func isZero(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.INT && lit.Value == "0"
}
