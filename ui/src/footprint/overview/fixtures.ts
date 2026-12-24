// A plan and receipts modelled on the mockup's real data (docs/mockups/
// footprint-passive.html, a read-only scan of the mads repo on 2026-12-20):
// three cards (an in-main Mostly, a still-going, a nobody-claims) and the
// week's receipts grouped by session. Work names are the T3 job's (P8), written
// by hand here.
import type {
  FootprintBag,
  FootprintPlan,
  FootprintReceipt,
} from "../../router/types";

export const FIXTURE_REPO = "/Users/drew/repo/mads";
const MB = 1024 * 1024;
const DAY = 24 * 60 * 60 * 1000;
const HOUR = 60 * 60 * 1000;

const synthBranches = [
  "synth-stream",
  "synth-q",
  "synth-label",
  "synth-label2",
  "synth-threads",
  "synth-stream-view",
  "synth-stream-view2",
  "synth-stream-replay",
  "synth-stream-gold",
  "synth-stream-score",
  "synth-prompts",
  "synth-prompts2",
  "synth-eval",
  "synth-eval2",
  "synth-cards",
  "synth-cards2",
];

const sha = (n: number) => n.toString(16).padStart(40, "0");

function work(
  key: string,
  branches: string[],
  fields: Pick<FootprintBag, "owner" | "bytes" | "untouched_since" | "card"> & {
    name: string;
    warnings?: string[];
    uncommitted?: Record<string, string>;
  },
): FootprintBag {
  const { name, ...rest } = fields;
  // `name` is P8's addition to the contract; carried as an extra property until it lands.
  return Object.assign(
    {
      key,
      repo: FIXTURE_REPO,
      members: branches.map((b) => `${FIXTURE_REPO}#${b}`),
      tips: Object.fromEntries(
        branches.map((b, i) => [b, sha(key.length * 100 + i + 1)]),
      ),
      tier: "card" as const,
    },
    rest,
    { name },
  );
}

export function fixturePlan(now: number = Date.now()): FootprintPlan {
  const ago = (days: number) => new Date(now - days * DAY).toISOString();
  return {
    scanned_at: new Date(now - 12 * 60 * 1000).toISOString(),
    bags: [
      work("synth-stream", synthBranches, {
        name: "task synthesis, one question per card",
        owner: {
          kind: "session",
          session_id: "ses_synth",
          session_name: "Rearchitecting MADS task synthesis",
          active: false,
        },
        bytes: 1229 * MB,
        untouched_since: ago(62),
        warnings: ["1 uncommitted change: Clean up discards it"],
        uncommitted: {
          [`${FIXTURE_REPO}#synth-stream-view`]: "fp-synth-stream-view",
        },
        card: {
          kind: "in_main",
          needs_check: false,
          answer: "mostly",
          evidence:
            "Main's synthesis view asks one question per card; this stack is an earlier draft of it.",
          primary: "clean_up",
          ask: { available: true },
        },
      }),
      work("bg-reveal2", ["bg-reveal2"], {
        name: "viewing the output of long-running background processes",
        owner: {
          kind: "session",
          session_id: "ses_bg",
          session_name: "background process reveal",
          active: false,
        },
        bytes: 677 * MB,
        untouched_since: ago(24),
        warnings: ["1 uncommitted change: Clean up discards it"],
        uncommitted: { [`${FIXTURE_REPO}#bg-reveal2`]: "fp-bg-reveal2" },
        card: {
          kind: "still_going",
          needs_check: false,
          primary: "keep",
          ask: { available: true },
        },
      }),
      work("ux-polish", ["ux-polish"], {
        name: "UX polish, part 2",
        owner: { kind: "none" },
        bytes: 0,
        untouched_since: ago(25),
        card: {
          kind: "nobody_claims",
          needs_check: false,
          primary: "keep",
          ask: { available: false, reason: "No session made this" },
        },
      }),
    ],
  };
}

export function fixtureReceipts(now: number = Date.now()): FootprintReceipt[] {
  return withIds(rawReceipts(now));
}

function withIds(rs: FootprintReceipt[]): FootprintReceipt[] {
  return rs.map((r, i) => ({ ...r, id: i + 1 }));
}

function rawReceipts(now: number): FootprintReceipt[] {
  const today = new Date(now - 2 * HOUR).toISOString();
  const thursday = new Date(now - 3 * DAY).toISOString();
  const until = new Date(now + 30 * DAY).toISOString();
  const removed = (
    session: string,
    name: string,
    mainDaysAgo: number,
    untouched: number | undefined,
    mb: number,
    cleanedAt: string,
  ): FootprintReceipt => ({
    repo: FIXTURE_REPO,
    bag_key: name.toLowerCase().replace(/[^a-z0-9]+/g, "-"),
    name,
    session_name: session,
    found_in_main_at: new Date(now - mainDaysAgo * DAY).toISOString(),
    untouched_days: untouched,
    kind: "removed",
    bytes: mb * MB,
    cleaned_at: cleanedAt,
    archive_refs: [
      `refs/mads/archive/2026-12-20/${name.toLowerCase().replace(/[^a-z0-9]+/g, "-")}`,
    ],
    undoable_until: until,
  });
  return [
    removed(
      "Remote mads access research",
      "Sign in from any device",
      19,
      19,
      788,
      today,
    ),
    removed(
      "Remote mads access research",
      "Peer lanes for remote sessions in the rail",
      24,
      24,
      772,
      today,
    ),
    removed(
      "Remote mads access research",
      "How remote devices reach each other (design notes)",
      16,
      16,
      446,
      today,
    ),
    removed(
      "Remote mads access research",
      '"Sign in on its host" notice for remote sessions',
      19,
      19,
      362,
      today,
    ),
    removed(
      "Launchpad Pills UX Polish",
      "Folder autocomplete in the Launchpad",
      24,
      undefined,
      676,
      today,
    ),
    removed(
      "Launchpad Pills UX Polish",
      "Launchpad pills",
      20,
      undefined,
      669,
      today,
    ),
    removed(
      "Debug subagent message spam",
      "Messages between subagents on the subagent page",
      19,
      undefined,
      676,
      thursday,
    ),
    {
      repo: FIXTURE_REPO,
      bag_key: "t1:caches",
      name: "Build caches in 6 folders",
      session_name: "",
      untouched_days: 9,
      kind: "cleared_rebuildables",
      bytes: 2150 * MB,
      cleaned_at: thursday,
      archive_refs: [],
      undoable_until: "0001-01-01T00:00:00Z",
    },
  ];
}
