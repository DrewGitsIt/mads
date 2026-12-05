# Harness install landscape (detection research, 2026-12-01)

Scope: how each coding-agent harness gets installed, where its binary lands, how to read its version, where config and auth live, how it updates itself, and how it speaks ACP. This builds on what `pkg/binlocate/binlocate.go` and `pkg/preflight/providers.go` already record (PATH first; goose's app bundle; `~/.local/bin/hermes-acp`; the codex standalone and ChatGPT.app paths; `--version` parsed with `parseSemverish`).

Legend: **S** = sourced (URL or file:line), **I** = inferred or unverified, **L** = seen on this Linux dev machine. Source line numbers are from repo HEADs on 2026-12-01 (codex `b6743d7`, opencode `569a8ae3`, gemini-cli `e98c23e`, qwen-code `8bf73930`, crush `3fb10fc`, cline `fa6a345`).

## Headline findings

1. **Several copies at different versions is the normal case.** On one machine Claude Code can exist as the native install, the VS Code extension's bundled binary, and Claude Desktop's own copy (L: `~/.config/Claude/claude-code/2.1.215` next to `~/.local/bin/claude` → 2.1.322). Codex can exist as the standalone install, the app-server daemon's copy, the ChatGPT app's bundled CLI (often an alpha build), and the VS Code extension's copy. Detection should list every copy, then pick the one the user's shell resolves (`$SHELL -lc 'command -v X'`, then follow symlinks), not just the first one found.
2. **On macOS, a GUI-launched mads usually has none of the usual install directories on PATH.** `~/.local/bin`, `~/.opencode/bin`, `~/.amp/bin`, nvm/volta/fnm npm globals and often `/opt/homebrew/bin` are missing (I; standard launchd PATH is `/usr/bin:/bin:/usr/sbin:/sbin`). Asking the login shell, plus probing known paths, is required.
3. **The ChatGPT desktop app *is* the Codex app.** The separate Codex.app was renamed to ChatGPT and kept bundle id `com.openai.codex`. The app shares `~/.codex` auth with the CLI, and updates its bundled CLI through Sparkle (macOS) or the Store/MSIX (Windows). **The path in binlocate is now stale for current builds:** since roughly 26.924 (Sept 2026) the CLI lives at `Contents/Resources/codex-cli/bin/codex` (details below).
4. **Self-updaters that rewrite whatever binary is running.** goose, Cline, Gemini, Qwen, OpenCode, Copilot, droid and Kiro update in place or into their own staging area. goose's updater does not check whether Homebrew or an app bundle owns the binary before replacing it. Codex's app-server daemon updates itself hourly. Version tracking must re-probe; caching the version once is not enough.
5. **Cursor CLI is changing to Grok Build** (cursor.com/docs/cli now 308-redirects to docs.grok.com; S via `curl -I`). The same `agent`/`cursor-agent` names may now point to a different product (I).
6. **The ACP registry is good for "latest version" and "how to launch in ACP mode", but not for detection.** It has no PATH binary names, install channels, version commands or config homes (see last section).

## 1. Install channels → binary paths

"GUI PATH?" means whether a desktop-launched process typically has the directory on PATH (mostly I on macOS; on Windows, user-PATH additions and WinGet Links usually are).

| Harness | Channel → path | GUI PATH? |
|---|---|---|
| **Claude Code** | Native `install.sh`/`install.ps1` → `~/.local/bin/claude` → `~/.local/share/claude/versions/<ver>` (Windows `%USERPROFILE%\.local\bin\claude.exe`); honors `XDG_DATA/STATE/CACHE_HOME` (S code.claude.com/docs/en/setup, troubleshoot-install; L) | No |
| | npm `@anthropic-ai/claude-code` → npm prefix `bin/claude` (native binary from `@anthropic-ai/claude-code-<plat>` optional deps); legacy `~/.claude/local/` (S) | nvm: no |
| | brew cask `claude-code` (stable) / `claude-code@latest` → `$HOMEBREW_PREFIX/bin/claude` (S formulae.brew.sh) | Often no |
| | winget `Anthropic.ClaudeCode` (S) → WinGet Links (I); apt/dnf/apk `claude-code` → `/usr/bin` (I) | Yes |
| | VS Code ext → `~/.vscode/extensions/anthropic.claude-code-<ver>-<plat>/resources/native-binary/claude` (S anthropics/claude-code#50408, #97022) | n/a |
| | Claude Desktop → see "Claude Desktop" below | n/a |
| **Codex** | `install.sh` → `${CODEX_INSTALL_DIR:-~/.local/bin}/codex` → `$CODEX_HOME/packages/standalone/current/bin/codex`; releases in `packages/standalone/releases/<ver>-<triple>`; on macOS `bin/codex` execs `CodexCLI.app/Contents/MacOS/codex` (S install.sh:16-25; L) | No (edits shell rc) |
| | `install.ps1` → `%LOCALAPPDATA%\Programs\OpenAI\Codex\bin` (+ user PATH) (S install.ps1:975-992) | Yes (I) |
| | npm/pnpm/bun `@openai/codex` → `codex.js` shim → `vendor/<triple>/bin/codex`; sets `CODEX_MANAGED_BY_*` (S codex-cli/bin/codex.js:80-95) | nvm: no |
| | brew **cask** `codex` (there is no formula) → `$HOMEBREW_PREFIX/bin/codex` (S) | Often no |
| | winget `OpenAI.Codex` portable, alias `codex` (S winget-pkgs) | Yes (I) |
| | App-server daemon → `$CODEX_HOME/packages/app-server-daemon/current/bin/codex` (S app-server-daemon/README.md; L) | n/a |
| | VS Code `openai.chatgpt` → `~/.vscode/extensions/openai.chatgpt-<ver>-<plat>/bin/<os-arch>/codex[.exe]` (S, paths quoted in openai/codex issues) | n/a |
| | ChatGPT app → see "Special focus" below | n/a |
| **goose** | `download_cli.sh` → `${GOOSE_BIN_DIR:-~/.local/bin}/goose` (S download_cli.sh:17-24,58-69); brew formula `block-goose-cli`, cask `block-goose` (S installation.md); Desktop: macOS `Goose.app/Contents/Resources/bin/goose` (already in binlocate), Windows `%LOCALAPPDATA%\Programs\Goose` (S), Linux deb/rpm (bundled-CLI path I) | No |
| **Kiro CLI** | `cli.kiro.dev/install` → `~/.local/bin/kiro-cli` (`/usr/local/bin` with `--global`); legacy macOS DMG → `/Applications/Kiro CLI.app` (S kiro.sh:19,517-631); brew cask `kiro-cli`; rpm/deb; Windows MSI via `install.ps1` (S install.ps1:33-70; per-user path I). 2.x also shipped `kiro-cli-chat` (S kiro.sh:11,493) | No |
| **Hermes** | `install.sh` → git clone in `$HERMES_HOME/hermes-agent`, launchers in `~/.local/bin/{hermes,hermes-agent,hermes-acp}` (S install.sh:29-30,1110-1136; setup-hermes.sh:217-221); Windows `%LOCALAPPDATA%\hermes\bin`; Electron desktop app; Docker/Nix/Termux (S) | No |
| **Gemini CLI** | npm `@google/gemini-cli`, brew `gemini-cli`, MacPorts, npx; SEA binary mode exists (S README:41-105, processUtils.ts:167-192). No official script (I) | nvm: no |
| **Qwen Code** | Standalone script → `~/.local/lib/qwen-code` + `~/.local/bin/qwen` (`QWEN_INSTALL_BIN_DIR/LIB_DIR`), writes `~/.qwen/source.json` (S install-qwen-standalone.sh:171-182,1306-1353); npm `@qwen-code/qwen-code`; brew `qwen-code` | No |
| **OpenCode** | `opencode.ai/install` (v1) and `/v2/install` → hard-coded `~/.opencode/bin/opencode` (v2 also adds an `opencode2` shim) (S install:80, v2/install:69,374-395); npm `opencode-ai` (v1) / `@opencode/cli` (v2); brew `opencode` + `anomalyco/tap`; winget `Anomaly.OpenCode` (S updater.ts) | No |
| **Crush** | brew `charmbracelet/tap/crush`, npm `@charmland/crush`, winget `charmbracelet.crush`, scoop, AUR, nix, deb/rpm (S README:37-78, .goreleaser.yml) | varies |
| **Cline** | npm `cline` → Bun-compiled native `@cline/cli-<os>-<arch>` (S apps/cli/DISTRIBUTION.md) | nvm: no |
| **Cursor** | `cursor.com/install` → `~/.local/share/cursor-agent/versions/<YYYY.MM.DD-sha>/` + symlinks `~/.local/bin/{agent,cursor-agent}` (S cursor.sh:78,110,130-131); macOS/Linux only | No |
| **Copilot** | `gh.io/copilot-install` → `~/.local/bin` (or `/usr/local/bin` as root) (S copilot.sh:128-132); brew `copilot-cli`; winget `GitHub.Copilot`; npm `@github/copilot` | varies |
| **Amp** | `install.sh` → `${AMP_HOME:-~/.amp}/bin/amp` + a symlink in the first of `~/.local/bin`, `~/bin`, `~/.bin` (S amp.sh:5-6,308,349-395); `install.ps1`; brew `ampcode/tap/ampcode` | No |
| **droid** | `app.factory.ai/cli` → `~/.local/bin/droid` (S droid.sh:74,115); brew cask `droid`; Windows `irm`; npm `droid` (`@factory/cli-<plat>`) | No |
| **aider** | `aider.chat/install.sh` → `uv tool install aider-chat` → `~/.local/bin/aider` (S aider.sh:1108-1115,1181); pipx; pip | No |

## 2. Version command and output

| Harness | Command | Output | Notes |
|---|---|---|---|
| Claude Code | `claude --version` | `2.1.322 (Claude Code)` (L) | Native installs also leave the version in the symlink target's dir name |
| Codex | `codex --version` | `codex-cli 0.172.0`; app copies often `0.171.0-alpha.13` (L, S #63315) | **No-exec option:** read `codex-package.json` (`"version"`, `"target"`) beside the package (S install-context/src/lib.rs:16-19; L) |
| goose | `goose --version` | ` 1.45.0` (leading space) (S cli.rs:79; L) | |
| Kiro | `kiro-cli --version` / `-V` | probably `kiro-cli X.Y.Z` (I) | |
| Hermes | `hermes-acp --version` | bare semver (S entry.py:96-111) | **Avoid `hermes --version`:** it prints several lines and makes a network update check (S _startup_fast.py:195-250) |
| Gemini / Qwen / Cline / OpenCode | `--version` | bare semver (S yargs/commander; exact output I for gemini/qwen) | |
| Crush | `crush --version` | `crush version 0.104.0`; ASCII logo when stdout is a TTY; AUR/`go install` builds print `v0.104.0` (S root.go:281-315) | Strip any leading `v` |
| Copilot | `copilot --version` | `GitHub Copilot CLI 1.0.88.` + a "Run 'copilot update'" line (S copilot-cli#4501) | Trailing period |
| Cursor | `agent --version` | probably `YYYY.MM.DD-<sha>` (I); may print `grok` once on Grok Build (I) | Not semver |
| Amp | `amp version` | unverified | |
| droid | `droid --version` | bare `1.20.0` (S Factory CI doc) | |
| aider | `aider --version` | `aider 0.86.2` (S args.py:631-632) | |

`parseSemverish` handles every row except Cursor's date-based version.

## 3. Config/auth home and offline signed-in check

| Harness | Home / relocation | Offline auth signal |
|---|---|---|
| Claude Code | `~/.claude/` + `~/.claude.json`; `CLAUDE_CONFIG_DIR` (S setup) | macOS: Keychain entry, keyed by config dir (exact name "Claude Code-credentials" I), falling back to `~/.claude/.credentials.json`; Linux/Windows: `.credentials.json` (S authentication). Env: `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`, `CLAUDE_CODE_USE_{BEDROCK,VERTEX,FOUNDRY}`. `claude auth status` prints JSON (`authMethod`, `configDirectory`) and exits 1 when signed out (S cli-reference; whether it needs the network I) |
| Codex | `CODEX_HOME` (must already exist), else `~/.codex` (S utils/home-dir/src/lib.rs:13-40) | `auth.json` with `auth_mode` (`chatgpt`, `apikey`, …), `tokens`, `OPENAI_API_KEY` (S login/src/auth/storage.rs:53+). If `cli_auth_credentials_store=keyring` (default `file`): keyring service `"Codex Auth"`, account `cli\|<sha256(CODEX_HOME)[:16]>` (S storage.rs:307-321). Env: `CODEX_API_KEY`, `OPENAI_API_KEY` |
| goose | `~/.config/goose/config.yaml` (Windows `%APPDATA%\Block\goose`); `GOOSE_PATH_ROOT` (S config-files.md) | `active_provider` + `providers.<p>.configured: true`; secrets in keyring, or `secrets.yaml` when `GOOSE_DISABLE_KEYRING` is set (S) |
| Kiro | `~/.kiro` (`settings/cli.json`); `KIRO_HOME` (V3) (S settings.md:377) | Sign-ins under KIRO_HOME (S); sqlite path I; `kiro-cli whoami --format json` (may need the network) |
| Hermes | `HERMES_HOME`, default `~/.hermes`; `profiles/<name>` (S hermes_constants.py:119-266) | `$HERMES_HOME/auth.json`, `.env`, `config.yaml` (S) |
| Gemini | `~/.gemini`; `GEMINI_CLI_HOME` replaces the home dir (S core/utils/paths.ts:19-27) | `oauth_creds.json`; or keychain service `gemini-cli-oauth` when `GEMINI_FORCE_ENCRYPTED_FILE_STORAGE` is set; `security.auth.selectedType` in settings.json; env `GEMINI_API_KEY`, `GOOGLE_GENAI_USE_VERTEXAI/GCA` (S) |
| Qwen | `~/.qwen`; `QWEN_HOME` (S storage.ts:193-200) | `settings.json` `security.auth.selectedType` + keys (Qwen OAuth discontinued 2026-04-15, S auth.ts:317) |
| OpenCode | XDG: `~/.config/opencode`, `~/.local/share/opencode`; `OPENCODE_CONFIG_DIR`, `OPENCODE_CONFIG`, `OPENCODE_DB` (S) | v1: `data/auth.json`; v2 moves credentials into SQLite (S migration 20260805200742) |
| Crush | `~/.config/crush/crush.json` (`CRUSH_GLOBAL_CONFIG`); data `~/.local/share/crush` (`CRUSH_GLOBAL_DATA`) (S load.go:1587-1645) | Keys in data `crush.json` (I) |
| Cline | `~/.cline`; `CLINE_DIR`, `CLINE_DATA_DIR` (S paths.ts:162-200) | `data/settings/providers.json` (S) |
| Cursor | `CURSOR_CONFIG_DIR` → `$XDG_CONFIG_HOME/cursor` → `~/.cursor` (S cursor.sh:134-140) | `cli-config.json`, `CURSOR_API_KEY` (I); no documented offline signal |
| Copilot | `~/.copilot`; `COPILOT_HOME`, `COPILOT_CACHE_HOME` (S docs.github.com) | OS credential store (service `copilot-cli`, I) or plaintext token in `~/.copilot/config.json`; env `COPILOT_GITHUB_TOKEN` > `GH_TOKEN` > `GITHUB_TOKEN` > gh CLI (S) |
| Amp | `~/.config/amp/settings.json` (S) | `AMP_API_KEY`; local secrets file I |
| droid | `~/.factory/settings.json` (S) | `FACTORY_API_KEY`; login file I |
| aider | `.aider.conf.yml` (git root/cwd/home), `.env`, `~/.aider/` (S) | No login; a provider key in env/config counts as signed in |

For mads: when spawning, pass every relocation env var through unchanged, otherwise mads reads a different home than the one the user runs.

## 4. Self-update

| Harness | Mechanism | Disable | Conflicts with package managers |
|---|---|---|---|
| Claude Code | Native and npm: background auto-update; `autoUpdatesChannel` latest/stable; keeps the 2 newest versions in `versions/`; stages in `~/.cache/claude`, `~/.claude/downloads`. `claude update`, `claude install [ver]`, `claude doctor` (S setup) | `DISABLE_AUTOUPDATER=1` (background only); `DISABLE_UPDATES` (all paths) | brew/winget/apt don't auto-update unless `CLAUDE_CODE_PACKAGE_MANAGER_AUTO_UPDATE=1` |
| Codex | TUI checks every 20 h into `$CODEX_HOME/version.json` (S tui/src/updates.rs:27-58, updates_cache.rs:18). `codex update` (S cli/src/main.rs:887-904). It detects the install method from `CODEX_MANAGED_BY_*`, then the standalone releases dir, then brew prefix, and runs npm/bun/pnpm/`brew upgrade --cask`/`install.sh` (S install-context/src/lib.rs:120-137, update_action.rs:47-71). **App-server daemon:** auto-updates 5 min after start, then hourly (S README) and also tracks `packages/standalone/auto-update-version` (S managed_install.rs:98; L) | `check_for_update_on_startup=false`; daemon: `updater.autoUpdateEnabled` in `app-server-daemon/settings.json` or `[features] daemon_updates=false` | install.sh warns when brew/npm copies shadow it (S install.sh:978-1104) |
| goose | `goose update [--canary]` swaps `current_exe()`, keeps `.old` (S update.rs:308-375); Desktop has its own updater | n/a (manual) | **Overwrites brew- or app-owned binaries (I)** |
| Kiro | Background download, installs on exit; `kiro-cli update [--check]` (S installation.md:260-275) | `app.disableAutoupdates`, `KIRO_NO_AUTO_UPDATE` | brew/deb/rpm: only prints instructions; Windows can have both a per-user and an all-users copy (S) |
| Hermes | `hermes update [--set-channel]` = git pull of the checkout; reads `.install_method` (S config.py:260-339) | n/a | Refuses docker/nix/managed installs; desktop app updates separately |
| Gemini | Auto-update spawns `npm i -g …@latest` (or pnpm/yarn/bun/volta); brew gets a notice only (S installationInfo.ts:47-220) | `general.enableAutoUpdate=false` | Warns when the updated copy isn't the one on PATH |
| Qwen | Auto-update; standalone installs self-replace with SHA256 and optional Ed25519 check (S standalone-update.ts:34-212) | `enableAutoUpdate=false` | brew detected |
| OpenCode | `update: disable\|notify\|auto`; `opencode upgrade [--major]`; detects method from realpath (S updater.ts:127-285) | `OPENCODE_DISABLE_AUTOUPDATE=1` | Skips volta/mise installs |
| Crush | Notifies only (S update.go:15) | n/a | none |
| Cline | Auto-update on startup via npm/pnpm/bun (S update.ts:92-135) | `CLINE_NO_AUTO_UPDATE=1`, `autoUpdateEnabled:false` | |
| Cursor | Auto-update + `agent update [--channel]` (I) | none documented | Channel switch to Grok (I) |
| Copilot | Auto-update into a package cache, then runs the newer cached build; `copilot update` (S) | `COPILOT_AUTO_UPDATE=false`, `--no-auto-update` | The installed binary is not necessarily the code that runs |
| Amp | Background update; `amp update` (S) | `amp.updates.mode`, `AMP_SKIP_UPDATE_CHECK=1` | |
| droid | Auto-update; `droid update` (S) | `FACTORY_DROID_AUTO_UPDATE_ENABLED=false` | npm build ships with auto-update off |
| aider | `--upgrade` (pip inside its own venv); `--check-update` (S) | `AIDER_CHECK_UPDATE=false` | Upgrading via pip drifts from uv/pipx metadata (I) |

## 5. ACP

| Harness | ACP |
|---|---|
| Claude Code | Adapter only: `@agentclientprotocol/claude-agent-acp` (`claude-agent-acp`; the old `@zed-industries/claude-code-acp` is deprecated) (S npm) |
| Codex | Adapter only: `@agentclientprotocol/codex-acp` (zed-industries/codex-acp is archived) (S) |
| goose | `goose acp` (S cli.rs:850) |
| Kiro | `kiro-cli acp` (S kiro.dev/docs/cli/acp) |
| Hermes | `hermes-acp` (S pyproject.toml:606-609) |
| Gemini | `--acp` (`--experimental-acp` deprecated) (S config.ts:373-380) |
| Qwen | `--acp` (S config.ts:652) |
| OpenCode | `opencode acp` (S commands.ts:123) |
| Crush | none (S, absent) |
| Cline | `cline --acp` (S program.ts:72) |
| Cursor | `cursor-agent acp` (S registry entry) |
| Copilot | `copilot --acp` (S cmd-ref:702) |
| Amp | third-party `amp-acp` adapter only (S) |
| droid | `droid exec --output-format acp` (registry uses `acp-daemon`) (S) |
| aider | none |

## Special focus: ChatGPT / Codex desktop apps, Claude Desktop

**(a) Bundled codex binary.** Codex.app was renamed ChatGPT; both names share bundle id `com.openai.codex`. Codex's own CLI looks for `ChatGPT.app` *or* `Codex.app` with that id (S codex-rs/cli/src/desktop_app/mac.rs:8,71). The brew cask `codex-app` is deprecated in favour of cask `chatgpt` (S). Bundled CLI paths:
- `ChatGPT.app/Contents/Resources/codex`: older builds. This is binlocate's current entry and explains the 0.154.0-alpha sighting.
- `ChatGPT.app/Contents/Resources/codex-cli/bin/codex`, which execs `codex-cli/CodexCLI.app/Contents/MacOS/codex`: builds since ~26.924. The old path disappeared and left user symlinks dangling (S openai/codex#48214, #63315).
- `Codex.app/Contents/Resources/codex`: mentioned by support but missing on fresh installs (S #62866).
- The apps honor `CODEX_CLI_PATH` as an override (S #40700, #63315).
- The legacy non-Codex consumer app id `com.openai.chat` probably has no CLI (I).

**(b) Shared auth.** Yes. Docs say the desktop app, CLI and IDE extension share the cached login in `~/.codex` (S developers.openai.com/codex/auth). So a user signed into the app is signed in for `codex app-server` with the default `CODEX_HOME`, unless they set a different `CODEX_HOME` or use the keyring store, whose account name hashes the CODEX_HOME path (I).

**(c) Updates.** The macOS app updates through Sparkle and replaces its bundled CLI with it (S/I issues #49803, #55084). Admins can turn this off with `[features] in_app_updates=false` (S /codex/enterprise/manage-app-updates). This does not touch the standalone CLI.

**(d) Windows.** MSIX package family `OpenAI.Codex_2p2nqsd0c76g0`, the same for Codex- and ChatGPT-branded builds (S windows.rs:34). Installs via Store `9PLM9XGG6VKS` or winget `OpenAI.ChatGPT`. Bundled binary: `C:\Program Files\WindowsApps\OpenAI.Codex_<ver>_x64__2p2nqsd0c76g0\app\resources\codex.exe`, copied at startup to `%LOCALAPPDATA%\OpenAI\Codex\bin\` (S #40700). The app uses `%USERPROFILE%\.codex`; WSL does not share it (S). Linux preview app: `.deb`/`.rpm`; bundled CLI path I.

**Claude Desktop.** Bundles and auto-updates its own Claude Code for the Code tab, which may differ from the `claude` on PATH (S code.claude.com/docs/en/desktop). Paths:
- Linux: `~/.config/Claude/claude-code/<ver>/claude` (L, 2.1.215).
- macOS: `~/Library/Application Support/Claude/claude-code/<ver>/claude.app/Contents/MacOS/claude` (older builds: `<ver>/claude`) (S anthropics/claude-code#90787, #26945). `~/Library/Logs/Claude/main.log` logs "Using Claude Code binary at:".
- Windows: probably `%APPDATA%\Claude\claude-code\<ver>\claude.exe` (I).

It shares `~/.claude` settings and skills, but **auth is separate**: it uses its own OAuth and ignores `ANTHROPIC_API_KEY`/`apiKeyHelper` (S authentication). So a user signed into Claude Desktop is not necessarily signed in for the CLI. On SSH remotes it installs copies to `~/.claude/remote/ccd-cli/` (S).

## Cross-harness standard: ACP registry

`https://cdn.agentclientprotocol.com/registry/v1/latest/registry.json` = `{"version":"1.0.0","agents":[…],"extensions":[]}` (S github.com/agentclientprotocol/registry, FORMAT.md).
- **Fields per agent:** `id`, `name`, `version`, `description`, `repository`, `website`, `authors`, `license`, `icon`, `distribution`.
- **`distribution` kinds:** `binary` (keyed by `{darwin,linux,windows}-{aarch64,x86_64}`, each with `archive`, `sha256`, `cmd`, `args`, `env`), `npx`, `uvx` (`package`, `args`, `env`).
- **Freshness:** an hourly cron bumps versions from npm/PyPI/GitHub releases, and CI verifies the ACP handshake.
- **46 agents**, including claude-acp, codex-acp, goose, kiro, gemini, qwen-code, opencode, opencode-v2, cline, cursor, github-copilot-cli, amp-acp, factory-droid, grok-build. Not listed: hermes, crush, aider.

Sample: `{"id":"factory-droid","version":"1.24.0","distribution":{"npx":{"package":"droid@1.24.0","args":["exec","--output-format","acp-daemon"],"env":{"DROID_DISABLE_AUTO_UPDATE":"true","FACTORY_DROID_AUTO_UPDATE_ENABLED":"false"}}}}`.

**Can we seed detection from it? Only partly.** Useful parts:
- a hourly-updated "latest version" feed;
- npm/PyPI package names (to match `npm ls -g` and `uv tool list` output);
- the ACP launch args;
- auto-update kill-switch env vars.

Missing:
- the PATH binary names (`agent`, `copilot`, `droid` are only implied);
- install channels and paths;
- version commands and output formats;
- config/auth homes and how to check sign-in offline;
- self-update mechanics;
- non-ACP harnesses.

Adapter entries (claude-acp, codex-acp, amp-acp) also carry the *adapter's* version, not the harness's.

Recommendation: keep a mads-owned per-harness manifest (the tables above), keyed to registry ids where they exist, and use the registry only for latest-version and ACP launch data.

## Suggested binlocate follow-ups (not done here)

- codex: add `{/,~/}Applications/{ChatGPT,Codex}.app/Contents/Resources/codex-cli/bin/codex` and `$CODEX_HOME/packages/app-server-daemon/current/bin/codex`; respect `CODEX_HOME` instead of hard-coding `~/.codex`.
- claude: add `~/.local/bin/claude`. Desktop and VS Code copies are versioned paths, so glob for them and report them; don't use them as the default.
- Resolve the user's real binary through the login shell, not only from mads' own PATH.
