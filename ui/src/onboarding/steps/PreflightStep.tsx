import { Button } from "../../components/Button/Button";
import { PreflightChecks } from "../../features/settings/PreflightChecks";
import { HarnessesCard } from "../../features/settings/sections/HarnessesCard";
import { usePreflight } from "../../features/settings/state/usePreflight";
import styles from "./PreflightStep.module.css";

export interface PreflightStepProps {
  onNext: () => void;
  onBack: () => void;
}

/**
 * Step 2/6: shares usePreflight with Settings > General (HANDOFF §4/§6), and
 * the Installed agents card with Settings > Agents & models.
 * "Continue" is never gated on preflight results — this is an informational
 * health check with fix guidance (spec §14.8-14.9), not a hard gate; a user
 * with a real environment problem still needs to reach Settings to see the
 * guidance and fix it, not get stuck in the wizard.
 */
export function PreflightStep({ onNext, onBack }: PreflightStepProps) {
  const preflight = usePreflight();

  return (
    <div className={styles.step}>
      <h2 className={styles.title}>Provider preflight</h2>
      <PreflightChecks checks={preflight.checks} loading={preflight.loading} onRerun={preflight.rerun} />
      {/* The agents already on this device, signed in or not, and which copy
          mads will run: the "install mads, keep your agent" moment
          (docs/HARNESS-DETECTION-DESIGN.md D4). */}
      <HarnessesCard />
      <div className={styles.actions}>
        <Button variant="ghost" onClick={onBack}>
          Back
        </Button>
        <Button variant="primary" onClick={onNext}>
          Continue
        </Button>
      </div>
    </div>
  );
}
