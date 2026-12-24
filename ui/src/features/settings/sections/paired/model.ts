import type { DeviceRow, Level, SelfDevice, UpdateBehind } from "../../../../router/devices";
import type { Envelope } from "../../../../router/types";
import { daysUntil, effectiveReachability, inDays, TAILSCALE_ID } from "./network";
import { showVersion } from "../../state/updateView";

/**
 * Settings → Paired devices' wording and rules, kept out of the components
 * so each is tested on its own (docs/mockups/paired-devices-v3.html, and
 * docs/MESH-AUTH-DESIGN.md "Settings → Paired devices (A7) UI").
 */

export type Kind = "computer" | "phone" | "unknown";

/** A device's kind, from the platform it reports: never chosen by the user. */
export function kindOf(platform: string | undefined): Kind {
  switch ((platform ?? "").toLowerCase()) {
    case "darwin":
    case "linux":
    case "windows":
      return "computer";
    case "ios":
    case "android":
      return "phone";
    default:
      return "unknown";
  }
}

const PLATFORM_LABEL: Record<string, string> = {
  darwin: "macOS",
  linux: "Linux",
  windows: "Windows",
  ios: "iOS",
  android: "Android",
};

export function platformLabel(platform: string | undefined): string {
  return PLATFORM_LABEL[(platform ?? "").toLowerCase()] ?? "unknown platform";
}

export const KIND_LABEL: Record<Kind, string> = { computer: "computer", phone: "phone", unknown: "device of unknown platform" };

/** The level a new pairing suggests for a kind. */
export const SUGGESTED: Record<Kind, Level> = { computer: "control", phone: "chat", unknown: "view" };

/** A level as the sentence's verb: "may [verb] mads on this …". */
export const VERB: Record<Level, string> = {
  none: "not use",
  view: "view",
  chat: "chat with",
  control: "control",
  admin: "administer",
};

export const LEVEL_DESC: Record<Level, string> = {
  none: "Nothing. It can't reach mads here.",
  view: "See sessions, transcripts and live output.",
  chat: "View, plus message, interrupt and answer prompts in sessions that already exist, at their trust.",
  control: "Everything you can do: start sessions at any trust, run a shell, commit, land and push.",
  admin: "Control, plus pairing devices and changing what they may do here. Only ever set on the device itself.",
};

export const rank = (l: Level | undefined): number => ["none", "view", "chat", "control", "admin"].indexOf(l ?? "none");

/** Raising to control or administer asks first. */
export function needsConfirm(from: Level, to: Level): boolean {
  return rank(to) > rank(from) && (to === "control" || to === "admin");
}

/** What raising a device to control (or administer) lets it do, for the confirmation. */
export function raiseLine(device: string, level: Level, host: string): string {
  const base = `${device} will be able to start Full access sessions, run a shell, and commit, land and push on ${host}.`;
  return level === "admin" ? `${base} It can also pair devices and change what every device may do there.` : base;
}

/** The host's own short name for "this …": "this MacBook-Air", "this pop-os". */
export function hostWord(self: SelfDevice | undefined): string {
  const name = self?.name?.trim();
  if (!name) return "device";
  // "Alexs-MacBook-Air" reads "this MacBook-Air": drop a possessive owner prefix.
  const m = /^[A-Za-z]+[’']?s-(.+)$/.exec(name);
  return m ? m[1] : name;
}

/** A row's level: no grant, and a grant at "" (none, its limits kept), both read none. */
export function levelOf(row: DeviceRow): Level {
  return row.grant?.level || "none";
}

export function kindOfRow(row: DeviceRow): Kind {
  return kindOf(row.remote?.platform);
}

/** Whether the device hosts mads sessions this one could view (and connect to). */
export function hostsSessions(row: DeviceRow): boolean {
  if (row.remote?.hosts_sessions !== undefined) return row.remote.hosts_sessions;
  if (kindOfRow(row) === "phone") return false;
  return Boolean(row.mesh_url);
}

export function isViewed(row: DeviceRow): boolean {
  return Boolean(row.mesh_url) && row.viewed !== false;
}

/**
 * A device that hosts sessions (it said so, or it's a computer that never
 * said) but this one has no address for it: worded as that, not as a
 * device that hosts nothing (F6).
 */
export function noAddress(row: DeviceRow): boolean {
  if (row.mesh_url) return false;
  return row.remote?.hosts_sessions ?? kindOfRow(row) === "computer";
}

function noAddressLine(row: DeviceRow, host: string): string {
  return `This ${host} has no address for ${row.name}: pair again, or run mads mesh address add.`;
}

/** A row this device views whose device no longer has this one paired (F6 R4): Re-pair. */
export function needsRepair(row: DeviceRow): boolean {
  return isViewed(row) && row.pairing_there === "not_paired";
}

/** Fingerprint in groups of four: the first four are its short form. */
export function fingerprintGroups(fp: string): string[] {
  return fp.match(/.{1,4}/g) ?? [];
}

export function shortFingerprint(fp: string): string {
  return fingerprintGroups(fp).slice(0, 4).join("-");
}

// --- Time ------------------------------------------------------------------------------

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/** "just now", "5 min ago", "3 h ago", then "Nov 18". */
export function relTime(iso: string | undefined, now: Date = new Date()): string {
  if (!iso) return "";
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) return "";
  const s = Math.max(0, Math.round((now.getTime() - t.getTime()) / 1000));
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${MONTHS[t.getMonth()]} ${t.getDate()}`;
}

/** "Nov 18, 08:12". */
export function dateTime(iso: string | undefined): string {
  if (!iso) return "";
  const t = new Date(iso);
  if (Number.isNaN(t.getTime())) return "";
  return `${MONTHS[t.getMonth()]} ${t.getDate()}, ${String(t.getHours()).padStart(2, "0")}:${String(t.getMinutes()).padStart(2, "0")}`;
}

// --- The row's cells ---------------------------------------------------------------------

export interface LetsCell {
  text: string;
  level: Level | "na";
  stale: boolean;
  tip: string;
}

/** "Lets this <host> …": what the device grants this one, from its hello. */
export function letsCell(row: DeviceRow, host: string, now?: Date): LetsCell {
  const dn = row.name;
  if (!hostsSessions(row)) {
    if (noAddress(row)) return { text: "—", level: "na", stale: false, tip: noAddressLine(row, host) };
    return { text: "—", level: "na", stale: false, tip: `${dn} doesn't host mads sessions, so there's nothing it could let this ${host} do.` };
  }
  if (!row.remote?.as_of) {
    return { text: "—", level: "na", stale: false, tip: "Not reached yet." };
  }
  const level: Level = row.remote.level ?? "none";
  if (row.reachability === "unreachable" || row.reachability === "no_shared_network") {
    return {
      text: VERB[level],
      level,
      stale: true,
      tip: `Last known, as of ${relTime(row.remote.as_of, now)}. This ${host} can't reach ${dn} right now.`,
    };
  }
  return {
    text: VERB[level],
    level,
    stale: false,
    tip: `What ${dn} lets this ${host} do with mads there. Set on ${dn}, in its Settings → Paired devices.`,
  };
}

export type Dot = "ok" | "warn" | "bad" | "off" | "muted";

export interface StatusCell {
  text: string;
  dot: Dot;
  tip: string;
}

function usedLine(row: DeviceRow, host: string, now?: Date): string {
  return row.last_used_at ? `It last used this ${host} ${relTime(row.last_used_at, now)}.` : `It has never used this ${host}.`;
}

/**
 * The Status column, worded by direction: a device that hosts mads says
 * whether this one reaches it; one that doesn't says when it last used
 * this one.
 */
export function statusCell(row: DeviceRow, host: string, now?: Date): StatusCell {
  const dn = row.name;
  // What the last check found on the other side (F6 R3, R4).
  if (row.pairing_there === "other_key") {
    return {
      text: "A different key answered",
      dot: "bad",
      tip: `A device with a different key answered at ${dn}'s address (was mads reinstalled there?). This ${host} won't pair with it again without a pairing code or a check code.`,
    };
  }
  if (needsRepair(row)) {
    return {
      text: `No longer paired on ${dn}`,
      dot: "warn",
      tip: `${dn} no longer has this ${host} paired, so it refuses this ${host}. Re-pair keeps this row as it is; only ${dn}'s side is new.`,
    };
  }
  if (!hostsSessions(row) || !row.reachability) {
    const never = !row.last_used_at;
    const last = `The last time ${dn} made a request to mads on this ${host}.`;
    return {
      text: never ? `Never used this ${host}` : `Last used this ${host} ${relTime(row.last_used_at, now)}`,
      dot: never ? "off" : "ok",
      tip: noAddress(row)
        ? `${last} ${noAddressLine(row, host)}`
        : hostsSessions(row)
          ? last
          : `${last} ${dn} doesn't host mads, so this ${host} never connects to it.`,
    };
  }
  // A device that stopped answering over Tailscale after its key's last
  // reported expiry: the likely cause, not a generic Offline.
  const reach = effectiveReachability(row);
  if (row.diagnosis === "tailscale_signed_out" && reach !== "connected") {
    return {
      text: "Probably signed out of Tailscale",
      dot: "bad",
      tip: `${dn} reached this ${host} over Tailscale, and its Tailscale sign-in was due to expire. Open the row for what to do.`,
    };
  }
  switch (reach) {
    case "connected": {
      if (row.diagnosis === "tailscale_key_expiring") {
        const days = daysUntil(row.remote?.tailscale_key_expiry, now) ?? 0;
        return {
          text: `Connected · Tailscale sign-in expires ${inDays(days)}`,
          dot: "warn",
          tip: `After that, Tailscale signs ${dn} out and this ${host} can't reach it. Turn off key expiry for ${dn} now, while it's reachable. Open the row.`,
        };
      }
      const via = row.path?.label || (row.path?.kind === "overlay" ? "a VPN" : row.path?.kind === "lan" ? "the local network" : "");
      const ms = row.path?.rtt_ms ?? row.rtt_ms;
      const how = via ? `Connected via ${via}${ms ? ` · ${ms} ms` : ""}.` : `Connected${ms ? ` · ${ms} ms` : ""}.`;
      return { text: "Connected", dot: "ok", tip: `${how} ${usedLine(row, host, now)}` };
    }
    case "unreachable":
      return {
        text: "Offline",
        dot: "bad",
        tip: `${dn} isn't answering. It may be asleep, or mads isn't running there. Open the row to troubleshoot.`,
      };
    case "no_shared_network":
      return {
        text: "Not reachable from this network",
        dot: "bad",
        tip: `${dn} uses a network this ${host} isn't on right now. Open the row to see why.`,
      };
    case "denied":
      // A device that only grants is the normal state, not a warning: Status
      // stays about reachability, and Lets says the rest (Q7, U3).
      return {
        text: "Reachable",
        dot: "muted",
        tip: `${dn} answers, but lets this ${host} not use mads there. That's set on ${dn}. ${usedLine(row, host, now)}`,
      };
    case "version_mismatch":
      return { text: "Needs a mads update", dot: "warn", tip: `${dn} runs a mads this one can't talk to. Update mads on both.` };
    case "unpaired":
      return { text: "Not paired", dot: "warn", tip: `No key is pinned for ${dn} here, so this ${host} never connects to it.` };
    default:
      return { text: "Checking…", dot: "muted", tip: `This ${host} hasn't reached ${dn} yet since it started.` };
  }
}

/** Why Show sessions is off limits, or "" when it can be switched. */
export function showSessionsWhy(row: DeviceRow, host: string): string {
  if (row.fingerprint && noAddress(row)) return noAddressLine(row, host);
  if (!hostsSessions(row) || !row.mesh_url || !row.fingerprint) return `${row.name} doesn't host mads sessions.`;
  if (row.remote?.as_of && !row.remote.level && row.reachability !== "unreachable") {
    return `${row.name} lets this ${host} not use mads, so there are no sessions to show.`;
  }
  return "";
}

// --- Activity ------------------------------------------------------------------------------

export type ActivityTone = "ok" | "neutral" | "info" | "bad";

/** A run of an activity line: plain text, or a name shown bold. */
export type ActivityPart = string | { bold: string };

export interface ActivityLine {
  seq: number;
  chip: { tone: ActivityTone; label: string };
  parts: ActivityPart[];
  time: string;
  at: string;
}

interface DevicePayload {
  name?: string;
  fingerprint?: string;
  level?: string;
  previous_level?: string;
  how?: string;
  code?: string;
  route?: string;
  method?: string;
  require_tailnet?: boolean;
  by?: string;
  platform?: string;
  /** device.settings_changed's MeshSettings. */
  networks?: { id: string; name?: string; ssid?: string; listen?: boolean; tailnet_check?: boolean }[];
  public?: boolean;
  network?: string;
  /** device.pair_declined: the joiner said the number didn't match. */
  joiner_mismatch?: boolean;
  mode?: string;
  /** device.pairing_abandoned. */
  abandoned?: number;
  started?: number;
  /** device.level_uncapped. */
  capability?: string;
  had_capability?: boolean;
  /** peer.reachability_changed: a connected device's path changing. */
  peer_id?: string;
  peer?: string;
  via?: { label?: string; addr?: string; kind?: string };
  via_from?: { label?: string; addr?: string; kind?: string };
  /** device.discoverable. */
  until?: string;
  renew?: boolean;
  closed_at?: string;
  reason?: string;
  /** session.device_sign_in: starting, or how it ended. */
  provider?: string;
  state?: string;
  /** update.*: the release (requested, staged, waiting), or its from and to. */
  version?: string;
  from?: string;
  to?: string;
  busy?: { turns: number; pipeline_tasks: number };
}

/** "device:<name>/<short>" → the device's current name (by its short fingerprint), else the name it had. */
function actorDevice(actor: string, rows: DeviceRow[]): string | undefined {
  const m = /^device:(.*)\/([^/]+)$/.exec(actor);
  if (!m) return undefined;
  const row = rows.find((r) => r.fingerprint && shortFingerprint(r.fingerprint).replace(/-/g, "") === m[2].replace(/-/g, ""));
  return row?.name ?? m[1];
}

const HOW: Record<string, string> = {
  code: "with a pairing code",
  accept: "by fingerprint (mads pair --accept)",
  ceremony: "in person",
};

/** A chosen network's name, from its id: what the settings payload carries. */
export function networkNameOf(n: { id: string; name?: string; ssid?: string }): string {
  if (n.id === TAILSCALE_ID) return "Tailscale";
  if (n.ssid) return `Wi-Fi “${n.ssid}”`;
  if (n.name) return n.name;
  if (n.id.startsWith("lan:")) return "a local network";
  const vpn = /^vpn:([^:]+)/.exec(n.id);
  if (vpn) return `VPN (${vpn[1][0].toUpperCase()}${vpn[1].slice(1)})`;
  if (n.id.startsWith("public")) return "the internet";
  return n.id;
}

/** A settings change, worded against the one before it (when the log has it). */
function settingsLine(p: DevicePayload, prev: DevicePayload | undefined): ActivityPart[] {
  if (!p.networks) {
    // The earlier form: only the tailnet switch.
    return [`Only accept devices on my tailnet turned ${p.require_tailnet === false ? "off" : "on"}`];
  }
  const chosen = p.networks.filter((n) => n.listen);
  const names = chosen.map(networkNameOf);
  const ts = chosen.find((n) => n.id === TAILSCALE_ID);
  if (prev?.networks) {
    const prevChosen = prev.networks.filter((n) => n.listen);
    const same = prevChosen.map((n) => n.id).join() === chosen.map((n) => n.id).join();
    if (same) {
      const prevTs = prevChosen.find((n) => n.id === TAILSCALE_ID);
      if (ts && prevTs && Boolean(ts.tailnet_check) !== Boolean(prevTs.tailnet_check)) {
        return [`Check Tailscale identity turned ${ts.tailnet_check ? "on" : "off"}`];
      }
      if (Boolean(p.public) !== Boolean(prev.public)) {
        return [p.public ? "Made reachable from the internet" : "No longer reachable from the internet"];
      }
    }
  }
  if (names.length === 0) return ["Mesh network turned off: this device listens nowhere"];
  return ["Mesh network set to ", { bold: names.join(" and ") }];
}

const REFUSAL: Record<string, string> = {
  full_trust_chat_refused: "sent a message to a Full access session. Refused: its messages to Full access sessions are refused here.",
  held_unsupported: "sent a message to a Full access session. Refused: messages from it are held, which this device can't do yet.",
  no_access: "asked for more than it may do here. Refused.",
  trust_ceiling: "asked for a session above its highest trust. Refused.",
  no_shell: "asked for a shell. Refused.",
  unpaired_device: "connected without being paired here. Refused.",
};

const lvl = (l: string | undefined): string => VERB[(l || "none") as Level] ?? l ?? "not use";

/**
 * Entries the log doesn't show: discovery probes (audit only), the setup
 * window's minute renewals (the Data Service leaves both out too), and a
 * level "no longer capped" for a device the tailnet policy never named (a
 * new pairing: there was no cap to drop).
 */
export function hiddenActivity(env: Envelope): boolean {
  if (env.type === "device.discovered") return true;
  const p = (env.payload ?? {}) as DevicePayload;
  if (env.type === "device.level_uncapped" && !p.had_capability) return true;
  return env.type === "device.discoverable" && Boolean(p.renew);
}

/**
 * One activity log entry, worded for the log. prev is the next older
 * device.settings_changed, so a settings change says what changed.
 */
export function activityLine(env: Envelope, rows: DeviceRow[], now?: Date, prev?: Envelope): ActivityLine {
  const p = (env.payload ?? {}) as DevicePayload;
  // A settings change is written under the store's own actor, with who
  // made it in the payload.
  const byDevice = actorDevice(env.type === "device.settings_changed" ? (p.by ?? "") : env.actor, rows);
  const named = (): ActivityPart[] => {
    let name = p.name || (p.fingerprint ? `Device ${shortFingerprint(p.fingerprint)}` : "");
    if (p.fingerprint) name = rows.find((r) => r.fingerprint === p.fingerprint)?.name ?? name;
    return name ? [{ bold: name }, " "] : [];
  };
  const by: ActivityPart[] = byDevice ? [", by ", { bold: byDevice }] : [", by this device"];
  const line = (tone: ActivityTone, label: string, parts: ActivityPart[]): ActivityLine => ({
    seq: env.seq,
    chip: { tone, label },
    parts,
    time: relTime(env.timestamp, now),
    at: env.timestamp,
  });
  const actor: ActivityPart[] = byDevice ? [{ bold: byDevice }, " "] : [];
  // A payload the Data Service couldn't read comes as {invalid_payload};
  // anything not an object is no better. Say so, rather than word it from
  // fields that aren't there.
  const raw = env.payload;
  if (raw !== undefined && (typeof raw !== "object" || raw === null || Array.isArray(raw) || "invalid_payload" in raw)) {
    return line("neutral", "Unreadable", [...actor, `${humanize(env.type)} (its details can't be read)`]);
  }
  switch (env.type) {
    case "device.paired": {
      // Said the same on both sides: who found and who approved differs (Q16).
      if (p.how === "discovered") return line("ok", "Paired", [...named(), `paired during setup; may ${lvl(p.level)} here`]);
      const how = HOW[p.how ?? ""];
      return line("ok", "Paired", [...named(), `paired${how ? ` ${how}` : ""}; may ${lvl(p.level)}`]);
    }
    case "device.introduced":
      return line("info", "Introduced", [...named(), ...(byDevice ? ["introduced by ", { bold: byDevice }] : ["introduced"]), `; may ${lvl(p.level)}`]);
    case "device.grant_changed":
      if ((p.level ?? "") === (p.previous_level ?? "")) return line("neutral", "Limits", [...named(), "limits changed", ...by]);
      return line("neutral", "Level", [...named(), `changed from ${lvl(p.previous_level)} to ${lvl(p.level)}`, ...by]);
    case "device.unpaired":
      // F6: removed at its own request (R1), or because it no longer has
      // this device paired (R4).
      if (p.by === "itself") return line("neutral", "Removed", [...named(), "removed this device, so it was removed here too"]);
      if (p.by === "reconcile") return line("neutral", "Removed", [...named(), "removed: it no longer has this device paired"]);
      return line("neutral", "Removed", [...named(), "removed", ...by]);
    case "device.refused": {
      const who = named();
      return line("bad", "Refused", [...(who.length ? who : ["A device "]), REFUSAL[p.code ?? ""] ?? `was refused (${p.code ?? "unknown"}).`]);
    }
    case "device.code_created":
      return line("neutral", "Code", ["A pairing code was made on this device"]);
    case "device.pair_requested":
      return line("info", "Request", [
        ...named(),
        p.mode === "discovered" ? "asked to pair, after finding this device during setup" : "asked to pair, with this device's pairing code",
      ]);
    case "device.pair_declined":
      if (p.joiner_mismatch) {
        return line("bad", "Undone", [...named(), "said the number on its screen didn't match, so it was removed here"]);
      }
      return line("neutral", "Declined", [...named(), "asked to pair; declined"]);
    case "device.settings_changed": {
      const prevPayload = prev?.payload && typeof prev.payload === "object" ? (prev.payload as DevicePayload) : undefined;
      return line("neutral", p.networks ? "Network" : "Setting", [...settingsLine(p, prevPayload), ...by]);
    }
    case "device.pair_started":
      return line("info", "Pairing", [...named(), p.network ? `started pairing, on ${p.network === TAILSCALE_ID ? "Tailscale" : "the mesh network"}` : "started pairing"]);
    case "device.pairing_abandoned":
      return line("bad", "Setup closed", [
        `Setup closed itself: ${p.abandoned ?? "several"} pairing${p.abandoned === 1 ? " was" : "s were"} started and never finished`,
      ]);
    case "device.level_uncapped":
      return line("neutral", "Level", [
        ...named(),
        `may now ${lvl(p.level)} mads here, as granted: the tailnet policy no longer holds it${p.had_capability ? ` to ${lvl(p.capability)}` : " back"}`,
      ]);
    case "peer.reachability_changed": {
      const name = rows.find((r) => r.id === p.peer_id)?.name ?? p.peer ?? "A device";
      const word = (v?: { label?: string; kind?: string }) => v?.label || (v?.kind === "lan" ? "the local network" : v?.kind === "overlay" ? "a VPN" : "another network");
      return line("neutral", "Path", [{ bold: name }, ` now reached via ${word(p.via)}`, ...(p.via_from ? [` (was ${word(p.via_from)})`] : [])]);
    }
    case "device.discoverable":
      if (p.closed_at || !p.until || Date.parse(p.until) <= Date.parse(env.timestamp)) {
        return line("neutral", "Setup", [p.reason === "abandoned_pairings" ? "Setup closed itself" : "Setup closed: this device stopped being findable"]);
      }
      return line("neutral", "Setup", ["Setup opened: other mads devices on the mesh network can find this device"]);
    case "session.device_message":
      return line("neutral", "Message", [...actor, "sent a message to a session"]);
    case "session.device_sign_in":
      return line(p.state === "signed_in" ? "ok" : "neutral", "Sign-in", [...actor, signInWords(p.state)]);
    case "update.requested":
      return line("info", "Update", [...actor, `asked this device to update to ${showVersion(p.version)}`]);
    case "update.staged":
      return line("neutral", "Update", [...updateBy(p), `${showVersion(p.version)} is ready on this device`]);
    case "update.waiting":
      return line("neutral", "Update", [...updateBy(p), `${showVersion(p.version)} waits for this device to be idle`]);
    case "update.switched":
      return line("ok", "Update", [...updateBy(p), `this device now runs ${showVersion(p.to)}`]);
    case "update.rolled_back":
      return line("bad", "Update", [...updateBy(p), `${showVersion(p.to)} didn't come up, so this device went back to ${showVersion(p.from)}${p.reason ? `: ${p.reason}` : ""}`]);
    case "harness.update_requested":
    case "harness.update_done":
    case "harness.update_failed":
    case "harness.pin_changed":
      return harnessLine(env.type, p as HarnessActionPayload, actor, line);
    default:
      return line("neutral", "Action", [...actor, humanize(env.type)]);
  }
}

/**
 * A paired device's harness action on this device (pkg/contracts
 * HarnessActionPayload, docs/HARNESS-DETECTION-DESIGN.md increment 4): named
 * by the device, as Drew asked.
 */
function harnessLine(
  type: string,
  p: HarnessActionPayload,
  actor: ActivityPart[],
  line: (tone: ActivityTone, label: string, parts: ActivityPart[]) => ActivityLine,
): ActivityLine {
  const agent = { bold: harnessName(p.harness) };
  switch (type) {
    case "harness.update_requested":
      return line("info", "Agents", [...actor, "asked to update ", agent, p.command ? ` (${p.command})` : ""]);
    case "harness.update_done":
      return p.to_version && p.to_version !== p.from_version
        ? line("ok", "Agents", [...actor, "updated ", agent, ` ${p.from_version ?? "?"} → ${p.to_version}`])
        : line("neutral", "Agents", [...actor, "updated ", agent, `: still ${p.to_version ?? p.from_version ?? "the same version"}`]);
    case "harness.update_failed":
      return line("bad", "Agents", [...actor, "couldn't update ", agent, p.error ? `: ${p.error}` : ""]);
    default:
      return line("neutral", "Agents", p.path ? [...actor, "chose which copy of ", agent, " runs: ", p.path] : [...actor, "set ", agent, " back to the copy its terminal runs"]);
  }
}

/** HarnessActionPayload (pkg/contracts/harness.go). */
interface HarnessActionPayload {
  harness?: string;
  command?: string;
  from_version?: string;
  to_version?: string;
  error?: string;
  path?: string;
}

// Keyed by harness catalog id (pkg/harnesscatalog), which for the
// Antigravity CLI is its binary, agy, not its adapter's registry name.
const HARNESS_NAMES: Record<string, string> = {
  agy: "Antigravity (Gemini)",
  "claude-code": "Claude Code",
  codex: "Codex (ChatGPT)",
  goose: "goose",
  hermes: "Hermes Agent",
  "kiro-cli": "Kiro CLI",
};

function harnessName(id: string | undefined): string {
  return (id && HARNESS_NAMES[id]) || id || "an agent";
}

/** "Asked for by mac: " before an update milestone the log says a device asked for (an admin reads who). */
function updateBy(p: DevicePayload): ActivityPart[] {
  // update.*'s `by` is the device that asked (not device.settings_changed's string).
  const asked = (p as { by?: unknown }).by;
  const name = asked && typeof asked === "object" ? (asked as { name?: string }).name : undefined;
  return name ? [{ bold: name }, " asked: "] : [];
}

/** A device's sign-in to a session's login here, as it started or ended. */
function signInWords(state?: string): string {
  switch (state) {
    case "starting":
      return "started signing in to a session's login here";
    case "signed_in":
      return "signed a session's login in here";
    case "failed":
      return "tried to sign a session's login in here; it failed";
    case "timed_out":
      return "tried to sign a session's login in here; it timed out";
    default:
      return "stopped signing in to a session's login here";
  }
}

/** "session.renamed" → "session renamed". */
function humanize(type: string): string {
  return type.replace(/[._]/g, " ");
}

/** The tag beside a device's name for its mads version (docs/RELEASES-DESIGN.md R1). */
export interface VersionNote {
  text: string;
  tone: "warn" | "muted";
  tip: string;
}

/**
 * The version tag for a row, or null. Only a different version warns
 * (decision 5). A custom build (uncommitted changes, decision 7) is shown,
 * never compared, never warned about. This device's own custom build isn't
 * repeated on every row; the bar at the top says it.
 *
 * A row with an update waiting (`offer`) shows only "Update available": the
 * update is the way to make the versions match, so "Different mads" on top of
 * it is the same news twice. Without an update to offer, "Different mads" stays.
 */
export function versionNote(row: DeviceRow, host: string, offer: UpdateOffer | null = null): VersionNote | null {
  const v = row.mads_version;
  switch (row.version_compare) {
    case "different":
      if (offer) return null;
      return {
        text: "Different mads",
        tone: "warn",
        tip: `${row.name} runs mads ${v}, not the version on this ${host}. Both still work together; update one so they match.`,
      };
    case "peer_active_work":
      return {
        text: "Custom build",
        tone: "muted",
        tip: `${row.name} runs a custom mads build (${v}), so it isn't compared with this ${host}.`,
      };
    default:
      return null;
  }
}

/**
 * A build that isn't a clean release: a dev run, a build with uncommitted
 * changes ("-dirty"), a build from after a tag ("v0.1.0-3-gabc1234") or one
 * with no stamp. A clean release is "v0.1.0" or "v0.1.0-rc.9".
 */
export function isCustomBuild(version: string | undefined): boolean {
  if (!version) return false;
  if (version.endsWith("-dirty") || /-\d+-g[0-9a-f]+$/.test(version)) return true;
  return !/^v?\d+\.\d+\.\d+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$/.test(version);
}

/** The version row in a device's details: a label, the version, and a line under it. */
export interface VersionDetail {
  label: "Update" | "Custom build" | "mads version";
  value: string;
  note?: string;
}

/**
 * The version row in a device's details, or null before a hello was heard.
 * One row, three readings: an update waiting (the version it would go to and
 * when this device last checked), a custom build (just its version), or the
 * version itself.
 */
export function versionDetail(row: DeviceRow, offer: UpdateOffer | null): VersionDetail | null {
  if (!row.version_compare) return null;
  const v = row.mads_version;
  if (offer) {
    const when = dateTime(offer.checkedAt);
    return { label: "Update", value: v ? `${v} → ${offer.target}` : offer.target, ...(when ? { note: `Last checked: ${when}` } : {}) };
  }
  if (!v) return { label: "mads version", value: "Unknown", note: "Too old to report one." };
  if (row.version_compare === "peer_active_work" || isCustomBuild(v)) return { label: "Custom build", value: v };
  return { label: "mads version", value: v };
}

/** This device's version for the bar at the top, with whether it's a custom build. */
export function selfVersion(version: string | undefined): { text: string; activeWork: boolean } | null {
  if (!version) return null;
  const activeWork = isCustomBuild(version);
  return { text: activeWork ? `mads ${version} · custom build` : `mads ${version}`, activeWork };
}

// --- Update available (docs/RELEASES-DESIGN.md R5, decisions 5, 7, 24) ---------------------

/**
 * A device runs a release older than the newest this device knows of. The
 * comparison is the Update Service's (UpdateBehind.behind): a dev, dirty or
 * unstamped build is never in it (decision 7). `target` and `checkedAt` are
 * what a later "Update" action (R6) would send and show.
 */
export interface UpdateOffer {
  target: string;
  checkedAt: string;
}

/** The offer for a device running `version`, or null: not behind, or nothing known yet. */
export function updateOffer(version: string | undefined, behind: UpdateBehind | undefined): UpdateOffer | null {
  const known = behind?.newest_known;
  if (!version || !known || !behind.behind.includes(version)) return null;
  return { target: known.version, checkedAt: known.checked_at };
}

export interface UpdateBadge {
  text: string;
  tone: "info";
  tip: string;
}

/** "Last checked Dec 1, 08:12", or "" when the date is unknown. */
function checkedAt(offer: UpdateOffer): string {
  const when = dateTime(offer.checkedAt);
  return when ? ` Last checked ${when}.` : "";
}

/** The badge beside a row's name. It stands in for "Different mads" (versionNote) when both would show. */
export function updateBadge(offer: UpdateOffer | null, deviceName: string): UpdateBadge | null {
  if (!offer) return null;
  return {
    text: "Update available",
    tone: "info",
    tip: `${deviceName} runs an older mads than ${offer.target}.${checkedAt(offer)}`,
  };
}

/** This device's own note for the bar at the top. */
export function selfUpdateNote(offer: UpdateOffer | null, host: string): { text: string; tip: string } | null {
  if (!offer) return null;
  return {
    text: `Update available: ${offer.target}`,
    tip: `This ${host} runs an older mads than ${offer.target}.${checkedAt(offer)} Update it in Settings → About.`,
  };
}
