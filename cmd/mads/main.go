// mads is the bootstrap CLI (W3.4): the way mads builds mads until the
// desktop app exists. It talks to a running Data Service, seeds task graphs,
// and drives Pipeline Engine runs, tailing the event log to the terminal.
//
//	mads new-session -name "Wave 4" [-workspace label]
//	mads seed        -session ses_x -file tasks.yaml
//	mads tasks       -session ses_x
//	mads template validate [name...]
//	mads run         -session ses_x -workspace ~/repo/mads [flags]
//	mads uninstall   [-keep-data] [-yes]
//	mads update      check | stage | apply [--now] | cancel | status [-router URL]
//	mads up          [--exit-on-stdin-close] [--restart] [--reuse-any]
//	mads versions    list [--json] | current | install DIR [--switch] [--force] | switch NAME | gc [--keep N]
//	mads orchestrate subjects | summary | send [-session ID] [-router URL]
//	mads footprint   [plan] [--json] [--fetch] [path...]
//	mads api [--data] METHOD PATH [-d BODY]
//	mads token rotate | ensure
//	mads hooks refresh [-data URL]
//	mads ps [-router URL]
//	mads device [--json]
//	mads pair --accept FINGERPRINT [--name NAME] [--grant LEVEL] | --list | --revoke FINGERPRINT|NAME
//	mads --version
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "new-session":
		err = cmdNewSession(os.Args[2:])
	case "providers":
		err = cmdProviders(os.Args[2:])
	case "personas":
		switch cmdPersonas(os.Args[2:]) {
		case 0:
		default:
			os.Exit(1)
		}
	case "seed":
		err = cmdSeed(os.Args[2:])
	case "tasks":
		err = cmdTasks(os.Args[2:])
	case "template":
		err = cmdTemplate(os.Args[2:], os.Stdout)
	case "run":
		err = cmdRun(os.Args[2:], os.Stdout)
	case "uninstall":
		err = cmdUninstall(os.Args[2:], os.Stdin, os.Stdout)
	case "update":
		err = cmdUpdate(os.Args[2:], os.Stdout)
	case "up":
		err = cmdUp(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	case "versions":
		err = cmdVersions(os.Args[2:], os.Stdout)
	case "orchestrate":
		err = cmdOrchestrate(os.Args[2:], os.Stdout)
	case "footprint":
		err = cmdFootprint(os.Args[2:], os.Stdout)
	case "api":
		err = cmdAPI(os.Args[2:], os.Stdin, os.Stdout)
	case "token":
		err = cmdToken(os.Args[2:], os.Stdout)
	case "ps":
		err = cmdPs(os.Args[2:], os.Stdout)
	case "hooks":
		err = cmdHooks(os.Args[2:], os.Stdout)
	case "device":
		err = cmdDevice(os.Args[2:], os.Stdout)
	case "mesh":
		err = cmdMesh(os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
	case "pair":
		if len(os.Args) > 2 && isPairSubcommand(os.Args[2]) {
			err = cmdPairSub(os.Args[2:], os.Stdin, os.Stdout)
		} else {
			err = cmdPair(os.Args[2:], os.Stdout)
		}
	case "internal":
		err = cmdInternal(os.Args[2:])
	case "-v", "--version", "version":
		fmt.Println("mads " + version)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mads:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `mads — drive the pipeline without the app (bootstrap runner)

  mads new-session -name NAME [-workspace LABEL] [-provider NAME] [-model ID] [-agent ID] [-data URL]
  mads providers [-router URL] [-name NAME]          # list harnesses (and one's models)
  mads seed        -session ID -file tasks.yaml    [-data URL]
  mads tasks       -session ID                     [-data URL]
  mads template validate [name...]                 [-data URL]
      no names given validates every stored template; exits non-zero if any
      named or stored template is invalid
  mads run         -session ID -workspace DIR      [-data URL]
      [-template default-implementation] [-provider claude-code|kiro-cli|goose|hermes|codex|antigravity|fake]
      [-model M] [-concurrency 5] [-isolated=true] [-worktree-root DIR]
      [-claude-args "--dangerously-skip-permissions"] [-stage-timeout 30m]
  mads uninstall   [-keep-data] [-yes]
  mads update check | stage | apply [--now] | cancel | status [-router URL]
      look for, download and switch to a newer release; mads update help
  mads up [--exit-on-stdin-close] [--restart] [--reuse-any]
      start (or reuse) the Data Service, Router and Mesh Service from this install and stay up; mads up --help
  mads versions list [--json] | current | install DIR [--switch] [--force] | switch NAME | gc [--keep N]
      the versioned install under $MADS_HOME/versions (current/previous pointers); mads versions help
  mads orchestrate subjects [-session ID] [-router URL]
  mads orchestrate summary  -subject ID [-session ID] [-router URL]
  mads orchestrate send     -subject ID -text TEXT [-wait 30s] [-session ID] [-router URL]
  mads footprint [--json] [--fetch] [-data URL] [path...]
      what agents left in your repos: branches, worktree folders, whether the
      work is in main and what is safe to clean up (read-only)
  mads footprint plan [--json] [--fetch] [-data URL] [path...]
      what passive cleanup would do per piece of work: tier, card or action,
      size, owner and why (read-only; nothing is deleted or changed)
  mads api [--data] [-router URL] [-data-url URL] METHOD PATH [-d BODY|@FILE|@-]
      call the Router (or, with --data, the Data Service) with the install token
  mads api --session ID METHOD PATH [-d BODY]      # a session or pipeline child's own API, over its socket
  mads ps [-router URL]                            # live children: id, pid, socket, state, uptime
  mads token rotate | ensure                       # the install token, $MADS_HOME/local.token
  mads hooks refresh [-data URL]                   # re-install the commit hook in every known repo
  mads device [--json]                             # this device's name and fingerprint (its device ID)
  mads pair --accept FINGERPRINT [--name NAME] [--grant view|chat|control|admin|none] [--view [--mesh-url URL]]
  mads pair --list [--json] | --revoke FINGERPRINT|NAME   # the devices paired with this host
  mads pair code | join [CODE] [--wait] | requests | approve ID --grant LEVEL | decline ID
  mads pair remove NAME|FINGERPRINT [--everywhere]        # pairing by code (D6), through the Router
  mads mesh setup | status | add | approve | code | join | set | remove | address add   # mads mesh --help
  mads --version

The Data Service must be running (make -C services/data run). Every command
sends the install token from $MADS_HOME/local.token (default ~/.mads).

-concurrency caps how many tasks run their agent stages at once (default 5).
Template dependencies express prerequisites, not anti-collision: two tasks
with no dependency between them are meant to run in parallel. Collision
avoidance is the land queue's job, not the scheduler's — every task's merge
funnels through one FIFO queue, so integration is always serialized no
matter how high -concurrency goes. A real collision comes back as a blocked
task naming the conflicting file and the trunk-side task that landed first,
never a silently broken trunk. Pass -concurrency 1 to serialize everything,
including agent stages, if you want that instead.
`)
}
