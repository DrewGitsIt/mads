import { useState } from "react";
import { Switch } from "../../../components/Switch/Switch";
import { setFlags } from "../../../featureFlags";
import { SettingRow } from "../SettingRow";
import { SettingsCard } from "../SettingsCard";
import type { UseConfig } from "../state/useConfig";
import type { FeatureFlags } from "../../../router/types";
import styles from "./ExperimentalSection.module.css";

const TOGGLES: Array<{ key: keyof FeatureFlags; label: string; description: string }> = [
  {
    key: "multi_repo",
    label: "Multi-repo workspaces",
    description: "A workspace can span more than one repository.",
  },
  {
    key: "linked_sessions",
    label: "Linked sessions",
    description: "Link sessions as leader and monitor: multi-select in the rail, link chooser, attributed digests.",
  },
  {
    key: "remote_registry",
    label: "Remote registry",
    description: "Browse and install agents, capabilities and templates from a remote registry.",
  },
  {
    key: "footprint_auto_cleanup",
    label: "Footprint auto-cleanup",
    description:
      "Clean up after agents by itself: clear rebuildable folders and remove work already in main. Each cleanup shows under Cleaned up, with Undo for 30 days.",
  },
  {
    key: "developer",
    label: "Developer options",
    description: "Show settings for testing mads itself, like the update manifest URL.",
  },
];

export interface ExperimentalSectionProps {
  config: UseConfig;
}

/**
 * Feature flag toggles: multi-repo, linked-sessions, remote-registry,
 * footprint auto-cleanup, developer
 * (HANDOFF §9). feature_flags applies live — it's not in
 * RESTART_REQUIRED_FIELDS (pkg/contracts/config.go's canonical set), so no
 * restart badge here.
 */
export function ExperimentalSection({ config }: ExperimentalSectionProps) {
  const { draft, saveFields } = config;
  const [saving, setSaving] = useState<keyof FeatureFlags | null>(null);

  if (!draft) return null;

  const toggle = async (key: keyof FeatureFlags) => {
    const nextFlags = { ...draft.feature_flags, [key]: !draft.feature_flags[key] };
    setSaving(key);
    // Only feature_flags — not the rest of the draft, which may hold unsaved edits.
    const ok = await saveFields({ feature_flags: nextFlags });
    if (ok) {
      setFlags({
        multiRepo: nextFlags.multi_repo,
        linkedSessions: nextFlags.linked_sessions,
        remoteRegistry: nextFlags.remote_registry,
      });
    }
    setSaving(null);
  };

  return (
    <div className={styles.panel}>
      <SettingsCard>
        {TOGGLES.map((item) => (
          <SettingRow
            key={item.key}
            label={item.label}
            htmlFor={`feature-flag-${item.key}`}
            help={item.description}
          >
            <Switch
              id={`feature-flag-${item.key}`}
              checked={draft.feature_flags[item.key]}
              disabled={saving === item.key}
              onChange={() => void toggle(item.key)}
            />
          </SettingRow>
        ))}
      </SettingsCard>
    </div>
  );
}
