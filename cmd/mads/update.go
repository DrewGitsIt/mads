package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/upctl"
)

const defaultRouterURL = "http://localhost:17373"

const updateUsage = `usage: mads update <subcommand> [-router URL]

  check          look for a newer release (reads the signed manifest)
  stage          download the release found by check and unpack it, without switching
  apply [--now]  ask mads up to switch to the staged release when nothing is
                 working; --now switches without waiting
  cancel         withdraw a pending apply
  status         what the Router knows: version, download, pending switch, busy

The Router does the work; mads up does the switching. With no mads up running
(a checkout started by scripts/app.sh), apply only records the request:
restart mads yourself to finish.
`

// routerUpdateStatus is GET /update/status, as far as the CLI prints it.
type routerUpdateStatus struct {
	CurrentVersion string `json:"current_version"`
	ManifestURL    string `json:"manifest_url"`
	Check          *struct {
		LatestVersion      string `json:"latest_version"`
		UpdateAvailable    bool   `json:"update_available"`
		Notes              string `json:"notes"`
		Detail             string `json:"detail"`
		AppUpdateAvailable bool   `json:"app_update_available"`
		AppReleaseURL      string `json:"app_release_url"`
	} `json:"check"`
	Stage struct {
		Phase   string `json:"phase"`
		Version string `json:"version"`
		Done    int64  `json:"done"`
		Total   int64  `json:"total"`
		Detail  string `json:"detail"`
	} `json:"stage"`
	Supervisor struct {
		Present bool               `json:"present"`
		Version string             `json:"version"`
		Switch  *upctl.SwitchState `json:"switch"`
	} `json:"supervisor"`
	PendingRequest *upctl.Request `json:"pending_request"`
	Busy           upctl.Busy     `json:"busy"`
}

// cmdUpdate dispatches `mads update`.
func cmdUpdate(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("update: expected a subcommand (check, stage, apply, cancel, status)")
	}
	switch args[0] {
	case "check":
		return cmdUpdateCheck(args[1:], out)
	case "stage":
		return cmdUpdateStage(args[1:], out)
	case "apply":
		return cmdUpdateApply(args[1:], out)
	case "cancel":
		return cmdUpdateCancel(args[1:], out)
	case "status":
		return cmdUpdateStatus(args[1:], out)
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(out, updateUsage)
		return nil
	default:
		return fmt.Errorf("update: unknown subcommand %q (want check, stage, apply, cancel or status)", args[0])
	}
}

func routerGet(ctx context.Context, routerURL, path string, v any) error {
	return routerCall(ctx, http.MethodGet, routerURL, path, nil, v)
}

func routerPost(ctx context.Context, routerURL, path string, body, v any) error {
	return routerCall(ctx, http.MethodPost, routerURL, path, body, v)
}

// routerCall sends the install token. Any 2xx is success; a refusal carries
// the Router's own message.
func routerCall(ctx context.Context, method, routerURL, path string, body, v any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(routerURL, "/")+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := routerClient().Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("router %s returned %d: %s", path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if v == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func updateFlags(name string, out io.Writer) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("update "+name, flag.ContinueOnError)
	fs.SetOutput(out)
	routerURL := fs.String("router", envOr("MADS_ROUTER_URL", defaultRouterURL), "Router base URL")
	return fs, routerURL
}

// cmdUpdateCheck is a user-initiated check, the same as the Settings button
// (decision 15). A manifest that can't be reached or verified is data, not a
// failure: it exits non-zero only when the Router itself can't be reached.
func cmdUpdateCheck(args []string, out io.Writer) error {
	fs, routerURL := updateFlags("check", out)
	if err := fs.Parse(args); err != nil {
		return err
	}
	var c struct {
		CurrentVersion     string `json:"current_version"`
		LatestVersion      string `json:"latest_version"`
		UpdateAvailable    bool   `json:"update_available"`
		Notes              string `json:"notes"`
		Detail             string `json:"detail"`
		AppUpdateAvailable bool   `json:"app_update_available"`
		AppReleaseURL      string `json:"app_release_url"`
	}
	if err := routerPost(context.Background(), *routerURL, "/update/check", nil, &c); err != nil {
		return fmt.Errorf("update check: %w", err)
	}
	_, _ = fmt.Fprintf(out, "current version: %s\n", c.CurrentVersion)
	switch {
	case c.Detail != "":
		_, _ = fmt.Fprintln(out, c.Detail)
	case c.UpdateAvailable:
		_, _ = fmt.Fprintf(out, "update available: %s\n", c.LatestVersion)
		if c.Notes != "" {
			_, _ = fmt.Fprintf(out, "\n%s\n", c.Notes)
		}
		_, _ = fmt.Fprintln(out, "\nnext: mads update stage")
	default:
		_, _ = fmt.Fprintln(out, "up to date")
	}
	if c.AppUpdateAvailable {
		_, _ = fmt.Fprintf(out, "a new mads app is available: %s\n", c.AppReleaseURL)
	}
	return nil
}

// cmdUpdateStage starts the download and follows it to the end.
func cmdUpdateStage(args []string, out io.Writer) error {
	fs, routerURL := updateFlags("stage", out)
	noWait := fs.Bool("no-wait", false, "start the download and return")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx := context.Background()
	var st routerUpdateStatus
	if err := routerPost(ctx, *routerURL, "/update/stage", nil, &st); err != nil {
		return fmt.Errorf("update stage: %w", err)
	}
	last := -1
	for !*noWait {
		switch st.Stage.Phase {
		case "staged":
			_, _ = fmt.Fprintf(out, "staged %s; next: mads update apply\n", st.Stage.Version)
			return nil
		case "failed":
			return fmt.Errorf("update stage: %s", st.Stage.Detail)
		case "downloading":
			if st.Stage.Total > 0 {
				if pct := int(st.Stage.Done * 100 / st.Stage.Total); pct/10 != last {
					last = pct / 10
					_, _ = fmt.Fprintf(out, "downloading %s: %d%%\n", st.Stage.Version, pct)
				}
			}
		default:
			return fmt.Errorf("update stage: the download stopped (phase %q)", st.Stage.Phase)
		}
		time.Sleep(500 * time.Millisecond)
		if err := routerGet(ctx, *routerURL, "/update/status", &st); err != nil {
			return fmt.Errorf("update stage: %w", err)
		}
	}
	_, _ = fmt.Fprintf(out, "stage: %s %s\n", st.Stage.Phase, st.Stage.Version)
	return nil
}

func cmdUpdateApply(args []string, out io.Writer) error {
	fs, routerURL := updateFlags("apply", out)
	now := fs.Bool("now", false, "switch now, without waiting for agents and pipelines to finish")
	if err := fs.Parse(args); err != nil {
		return err
	}
	mode := upctl.ModeWhenIdle
	if *now {
		mode = upctl.ModeNow
	}
	var st routerUpdateStatus
	if err := routerPost(context.Background(), *routerURL, "/update/apply", map[string]string{"mode": mode}, &st); err != nil {
		return fmt.Errorf("update apply: %w", err)
	}
	name := ""
	if st.PendingRequest != nil {
		name = st.PendingRequest.Name
	}
	switch {
	case !st.Supervisor.Present:
		_, _ = fmt.Fprintf(out, "recorded the switch to %s, but mads up isn't running (these services weren't started by it). Restart mads to finish.\n", name)
	case *now:
		_, _ = fmt.Fprintf(out, "switching to %s now\n", name)
	default:
		_, _ = fmt.Fprintf(out, "will switch to %s when nothing is working (%s now)\n", name, busyText(st.Busy))
	}
	return nil
}

func cmdUpdateCancel(args []string, out io.Writer) error {
	fs, routerURL := updateFlags("cancel", out)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := routerCall(context.Background(), http.MethodDelete, *routerURL, "/update/apply", nil, nil); err != nil {
		return fmt.Errorf("update cancel: %w", err)
	}
	_, _ = fmt.Fprintln(out, "no switch pending")
	return nil
}

func cmdUpdateStatus(args []string, out io.Writer) error {
	fs, routerURL := updateFlags("status", out)
	if err := fs.Parse(args); err != nil {
		return err
	}
	var st routerUpdateStatus
	if err := routerGet(context.Background(), *routerURL, "/update/status", &st); err != nil {
		return fmt.Errorf("update status: %w", err)
	}
	_, _ = fmt.Fprintf(out, "current version: %s\nmanifest: %s\n", st.CurrentVersion, st.ManifestURL)
	switch c := st.Check; {
	case c == nil:
		_, _ = fmt.Fprintln(out, "checked: not since the Router started")
	case c.Detail != "":
		_, _ = fmt.Fprintf(out, "checked: %s\n", c.Detail)
	case c.UpdateAvailable:
		_, _ = fmt.Fprintf(out, "checked: %s is available\n", c.LatestVersion)
	default:
		_, _ = fmt.Fprintln(out, "checked: up to date")
	}
	_, _ = fmt.Fprintf(out, "download: %s", st.Stage.Phase)
	if st.Stage.Version != "" {
		_, _ = fmt.Fprintf(out, " %s", st.Stage.Version)
	}
	if st.Stage.Detail != "" {
		_, _ = fmt.Fprintf(out, " (%s)", st.Stage.Detail)
	}
	_, _ = fmt.Fprintln(out)
	if st.Supervisor.Present {
		_, _ = fmt.Fprintf(out, "mads up: running %s\n", st.Supervisor.Version)
	} else {
		_, _ = fmt.Fprintln(out, "mads up: not running")
	}
	if r := st.PendingRequest; r != nil {
		_, _ = fmt.Fprintf(out, "pending: switch to %s (%s)%s\n", r.Name, r.Mode, byText(r.By))
	}
	if sw := st.Supervisor.Switch; sw != nil {
		_, _ = fmt.Fprintf(out, "switch: %s to %s", sw.Phase, sw.To)
		if sw.Detail != "" {
			_, _ = fmt.Fprintf(out, ": %s", sw.Detail)
		}
		_, _ = fmt.Fprintln(out)
	}
	_, _ = fmt.Fprintf(out, "busy: %s\n", busyText(st.Busy))
	return nil
}

// byText says which paired device asked for an update, for status lines.
func byText(b *upctl.By) string {
	if b == nil {
		return ""
	}
	if b.Name != "" {
		return ", asked for by " + b.Name
	}
	return ", asked for by a paired device"
}

func busyText(b upctl.Busy) string {
	return fmt.Sprintf("%d working, %d pipeline tasks", b.Turns, b.PipelineTasks)
}

// defaultMadsHome mirrors services/router/main.go's own resolution (same env
// var family) — intentional small duplication for a handful of lines.
func defaultMadsHome() string {
	if dir := os.Getenv("MADS_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".mads"
	}
	return filepath.Join(home, ".mads")
}
