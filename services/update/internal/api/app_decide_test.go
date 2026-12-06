package api

import (
	"testing"

	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update"
)

func TestDecideApp(t *testing.T) {
	t.Parallel()
	appimage := &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "0.9.0", ShellAPI: 1, Path: "/x/mads.AppImage"}
	staged := &update.StagedApp{Version: "v1.0.0", Kind: upctl.AppAppImage, Name: "mads.AppImage", Dir: "/s"}
	cases := []struct {
		name       string
		in         appInput
		wantNil    bool
		wantAction string
		failed     bool
		newer      bool
	}{
		{name: "no shell", in: appInput{Info: nil, Target: "v1.0.0"}, wantNil: true},
		{name: "headless", in: appInput{Info: &upctl.AppInfo{Kind: upctl.AppNone}, Target: "v1.0.0"}, wantNil: true},
		{name: "nothing to update to", in: appInput{Info: appimage}, wantAction: ""},
		{name: "app already at target", in: appInput{Info: &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1.0.0"}, Target: "v1.0.0", HasPackage: true}, wantAction: ""},
		{name: "package available, not downloaded", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true}, wantAction: appActionDownload},
		{name: "downloading", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, Downloading: true}, wantAction: ""},
		{name: "staged", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, Staged: staged}, wantAction: appActionInstall},
		{name: "installed, relaunch", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, Staged: staged, Installed: true}, wantAction: appActionRelaunch},
		{name: "download failed", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, StageErr: "sha256 mismatch"}, wantAction: "", failed: true},
		{name: "no package for this kind", in: appInput{Info: &upctl.AppInfo{Kind: upctl.AppMac, Version: "0.9.0"}, Target: "v1.0.0"}, wantAction: "", failed: true},
		{name: "needs a newer shell", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, Staged: staged, ShellAPIRequired: 2}, wantAction: appActionInstall, newer: true},
		{name: "newer shell installed", in: appInput{Info: appimage, Target: "v1.0.0", HasPackage: true, Staged: staged, Installed: true, ShellAPIRequired: 2}, wantAction: appActionRelaunch},
		{name: "shell api unknown never needs newer", in: appInput{Info: &upctl.AppInfo{Kind: upctl.AppDeb, Version: "0.9.0"}, Target: "v1.0.0", HasPackage: true, ShellAPIRequired: 2}, wantAction: appActionDownload},
		{name: "dev app never lags", in: appInput{Info: &upctl.AppInfo{Kind: upctl.AppDeb, Version: "dev"}, Target: "v1.0.0", HasPackage: true}, wantAction: ""},
	}
	for _, c := range cases {
		got := decideApp(c.in)
		if c.wantNil {
			if got != nil {
				t.Errorf("%s: got %+v, want nil", c.name, got)
			}
			continue
		}
		if got == nil {
			t.Errorf("%s: nil", c.name)
			continue
		}
		if got.Action != c.wantAction || got.Failed != c.failed || got.NeedsNewerApp != c.newer {
			t.Errorf("%s: action %q failed %v newer %v (detail %q), want %q %v %v", c.name, got.Action, got.Failed, got.NeedsNewerApp, got.Detail, c.wantAction, c.failed, c.newer)
		}
		if c.failed && got.Detail == "" {
			t.Errorf("%s: failed with no detail", c.name)
		}
	}
}

func TestShellGate(t *testing.T) {
	t.Parallel()
	app := func(api int) *upctl.AppInfo { return &upctl.AppInfo{Kind: upctl.AppAppImage, ShellAPI: api} }
	cases := []struct {
		name      string
		info      *upctl.AppInfo
		required  int
		installed bool
		ok        bool
	}{
		{"no shell", nil, 5, false, true},
		{"headless", &upctl.AppInfo{Kind: upctl.AppNone}, 5, false, true},
		{"shell did not say its api", app(0), 5, false, true},
		{"equal", app(2), 2, false, true},
		{"shell newer", app(3), 2, false, true},
		{"release needs more", app(1), 2, false, false},
		{"release needs more, app installed", app(1), 2, true, true},
		{"release does not say", app(1), 0, false, true},
	}
	for _, c := range cases {
		ok, detail := shellGate(c.info, c.required, c.installed)
		if ok != c.ok || (!ok && detail == "") || (ok && detail != "") {
			t.Errorf("%s: ok=%v detail=%q, want ok=%v", c.name, ok, detail, c.ok)
		}
	}
}
