import { IconRail } from "../components/IconRail/IconRail";
import { ToastViewport } from "../components/Toast/Toast";
import { FootprintDemoClient } from "./demoClient";
import { FootprintSurface } from "./FootprintSurface";
import styles from "./FootprintDemo.module.css";

// No real Router here: the fixture is a real machine's snapshot, cleanup is
// simulated (demoClient), and a refresh "scans" for 1.5 s so the fetching
// state and the polling fallback (no footprint.updated event) both show.
class ScanningDemoClient extends FootprintDemoClient {
  async refreshFootprint(fetch: boolean): Promise<void> {
    this.footprintRefreshCalls.push(fetch);
    this.footprint.scanning = true;
    setTimeout(() => {
      this.footprint.scanning = false;
      this.footprint.scanned_at = new Date().toISOString();
    }, 1500);
  }
}

const client = new ScanningDemoClient();
const noEvents = () => () => {};

/** Demo mount: the Footprint surface standalone against the fixture snapshot. */
export function FootprintDemo() {
  return (
    <div className={styles.host}>
      <IconRail
        items={[
          { id: "sessions", label: "Sessions", icon: "S" },
          { id: "dashboard", label: "Dashboard", icon: "D" },
          { id: "footprint", label: "Footprint", icon: "F" },
        ]}
        activeId="footprint"
      />
      <div className={styles.main}>
        <ToastViewport>
          <FootprintSurface client={client} subscribe={noEvents} />
        </ToastViewport>
      </div>
    </div>
  );
}
