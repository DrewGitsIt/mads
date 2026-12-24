package api

import (
	"net/http"
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

func TestSessionRoutesRoundTrip(t *testing.T) {
	srv, _ := newTestServer(t)

	var sess contracts.Session
	resp := doJSON(t, srv, "POST", "/sessions", contracts.Session{
		Name: "Add auth", Workspace: "mads-core",
	}, &sess)
	if resp.StatusCode != http.StatusCreated || sess.ID == "" {
		t.Fatalf("create: status %d, %+v", resp.StatusCode, sess)
	}

	// A file change through the API gets attribution from the session's
	// isolation (worktree default → attributed even when only observed).
	var fc contracts.FileChange
	doJSON(t, srv, "POST", "/sessions/"+sess.ID+"/files", contracts.FileChange{
		Path: "main.go", Change: "modified", Origin: contracts.OriginObserved,
	}, &fc)
	if !fc.Attributed {
		t.Error("worktree session: observed change should be attributed (spec §5)")
	}

	// Commit with a trailer resolves through rung 1.
	var task contracts.Task
	doJSON(t, srv, "POST", "/tasks", contracts.Task{
		Title: "T", SessionID: sess.ID, Source: "user",
	}, &task)
	var commit contracts.Commit
	doJSON(t, srv, "POST", "/sessions/"+sess.ID+"/commits", map[string]any{
		"hash": "deadbeef", "message": "fix the thing\n\nTask: " + task.ID,
		"trailer_task_id": task.ID,
	}, &commit)
	if commit.LinkedVia != contracts.LinkedViaTrailer || commit.TaskID != task.ID {
		t.Errorf("trailer linkage over HTTP: %+v", commit)
	}

	var commits []contracts.Commit
	doJSON(t, srv, "GET", "/sessions/"+sess.ID+"/commits", nil, &commits)
	if len(commits) != 1 {
		t.Errorf("commit list: %d", len(commits))
	}

	// Activity filter on the list.
	var active []contracts.Session
	doJSON(t, srv, "GET", "/sessions?activity=active", nil, &active)
	if len(active) != 1 {
		t.Errorf("active filter: %d", len(active))
	}

	if resp := doJSON(t, srv, "DELETE", "/sessions/"+sess.ID, nil, nil); resp.StatusCode != 200 {
		t.Fatalf("delete: status %d", resp.StatusCode)
	}
	if resp := doJSON(t, srv, "GET", "/tasks/"+task.ID, nil, nil); resp.StatusCode != 404 {
		t.Errorf("task survived session delete: status %d", resp.StatusCode)
	}
}

func TestFolderOwnersRoute(t *testing.T) {
	srv, _ := newTestServer(t)
	var sess contracts.Session
	doJSON(t, srv, "POST", "/sessions", contracts.Session{Name: "Owner"}, &sess)
	doJSON(t, srv, "POST", "/sessions/"+sess.ID+"/files", contracts.FileChange{
		Path: "/r/wt/a.go", Change: "modified", Origin: contracts.OriginToolUse,
	}, nil)

	var resp contracts.FolderOwnersResponse
	doJSON(t, srv, "POST", "/file-changes/folder-owners", contracts.FolderOwnersRequest{Folders: []string{"/r/wt", "/r/none"}}, &resp)
	if len(resp.Owners) != 1 || resp.Owners[0].SessionID != sess.ID || resp.Owners[0].SessionName != "Owner" || resp.Owners[0].Rows != 1 {
		t.Errorf("owners = %+v", resp.Owners)
	}
	var empty contracts.FolderOwnersResponse
	doJSON(t, srv, "POST", "/file-changes/folder-owners", contracts.FolderOwnersRequest{}, &empty)
	if empty.Owners == nil {
		t.Error("empty answer should be [] not null")
	}
}

func TestCommitOwnersRoute(t *testing.T) {
	srv, _ := newTestServer(t)
	var sess contracts.Session
	doJSON(t, srv, "POST", "/sessions", contracts.Session{Name: "Owner"}, &sess)
	doJSON(t, srv, "POST", "/sessions/"+sess.ID+"/commits", contracts.Commit{
		Hash: "abc123", Message: "work", Repo: "/r",
	}, nil)

	var resp contracts.CommitOwnersResponse
	doJSON(t, srv, "POST", "/commits/owners", contracts.CommitOwnersRequest{Hashes: []string{"abc123", "zzz"}}, &resp)
	if len(resp.Owners) != 1 || resp.Owners[0].Hash != "abc123" || resp.Owners[0].SessionID != sess.ID || resp.Owners[0].SessionName != "Owner" {
		t.Errorf("owners = %+v", resp.Owners)
	}
	// After the session is deleted the record keeps its name.
	doJSON(t, srv, "DELETE", "/sessions/"+sess.ID, nil, nil)
	var after contracts.CommitOwnersResponse
	doJSON(t, srv, "POST", "/commits/owners", contracts.CommitOwnersRequest{Hashes: []string{"abc123"}}, &after)
	if len(after.Owners) != 1 || after.Owners[0].SessionID != "" || after.Owners[0].SessionName != "Owner" {
		t.Errorf("owners after delete = %+v", after.Owners)
	}
	var empty contracts.CommitOwnersResponse
	doJSON(t, srv, "POST", "/commits/owners", contracts.CommitOwnersRequest{}, &empty)
	if empty.Owners == nil {
		t.Error("empty answer should be [] not null")
	}
}
