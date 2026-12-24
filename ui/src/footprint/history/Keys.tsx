// Keys legend for the unfolded lane (mockup keyHtml).
import type { ReactNode } from "react";
import { tipColor } from "./colors";
import styles from "./HistoryView.module.css";

const SAFE = tipColor("safe");

function Key({ children, text }: { children: ReactNode; text: string }) {
  return (
    <span className={styles.key}>
      <svg width={34} height={14} aria-hidden>
        {children}
      </svg>
      {text}
    </span>
  );
}

export function Keys() {
  return (
    <div className={styles.keys} data-testid="history-keys">
      <Key text="main">
        <line
          x1={0}
          x2={34}
          y1={7}
          y2={7}
          stroke="var(--text2)"
          strokeWidth={3}
        />
      </Key>
      <Key text="branch leaves its host">
        <path
          d="M0,3 C6,3 0,11 6,11 L34,11"
          fill="none"
          stroke={SAFE}
          strokeWidth={1.6}
        />
      </Key>
      <Key text="merged back">
        <path
          d="M0,11 L22,11 C28,11 22,3 28,3 L34,3"
          fill="none"
          stroke={SAFE}
          strokeWidth={1.6}
        />
      </Key>
      <Key text="in main as other commits">
        <path
          d="M0,11 C10,11 4,3 14,3"
          fill="none"
          stroke={SAFE}
          strokeWidth={1.6}
          strokeDasharray="3 3"
        />
      </Key>
      <Key text="fast-forwarded on its host">
        <line
          x1={0}
          x2={34}
          y1={7}
          y2={7}
          stroke="var(--text2)"
          strokeWidth={1.6}
        />
        <circle
          cx={17}
          cy={7}
          r={3}
          fill="var(--bg0)"
          stroke={SAFE}
          strokeWidth={1.6}
        />
      </Key>
      <Key text="tip: folder (area = disk) · no folder">
        <circle cx={8} cy={7} r={6} fill={SAFE} />
        <circle
          cx={26}
          cy={7}
          r={3}
          fill="var(--bg0)"
          stroke={SAFE}
          strokeWidth={1.6}
        />
      </Key>
    </div>
  );
}
